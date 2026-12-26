// cspell:ignore dbconn

// Package dbconn is documented in dbconn.go.
package dbconn

import "context"

// Server tells Version how to get, record and check the version V of a server; all
// three functions are required.
type Server[V any] struct {
	// Query asks the server for its version.
	Query func(ctx context.Context) (V, error)
	// Record writes the first version that Query returns.
	Record func(v V)
	// Check returns the error of a version that the caller does not support.
	Check func(v V) error
}

// Version keeps the version of a server. It is safe for concurrent use.
type Version[V any] struct {
	s   Server[V]
	sem chan struct{}
	got bool
	v   V
}

// NewVersion returns the Version of s.
func NewVersion[V any](s Server[V]) *Version[V] {
	return &Version[V]{s: s, sem: make(chan struct{}, 1)}
}

// Get returns the kept version or calls Query once and records its result. A failed
// query is not kept: the next call queries again. A version that Check rejects is kept
// and returned with the error of Check.
func (k *Version[V]) Get(ctx context.Context) (V, error) {
	var zero V
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	select {
	case k.sem <- struct{}{}:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	defer func() { <-k.sem }()
	if !k.got {
		v, err := k.s.Query(ctx)
		if err != nil {
			return zero, err
		}
		k.s.Record(v)
		k.got, k.v = true, v
	}
	if err := k.s.Check(k.v); err != nil {
		return k.v, err
	}
	return k.v, nil
}
