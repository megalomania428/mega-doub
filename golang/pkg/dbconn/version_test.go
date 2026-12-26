// cspell:ignore dbconn

package dbconn_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/dbconn"
)

// errQuery and errOld are the errors of the queries and of the check of the tests.
var (
	errQuery = errors.New("query failed")
	errOld   = errors.New("too old")
)

// versionServer is the server of the tests: its answers go out in order, the last one
// repeats.
type versionServer struct {
	mu       sync.Mutex
	answers  []int // 0 is a failed query
	queries  atomic.Int32
	recorded []int
}

// server returns the functions of the server; a version below 10 is too old.
func (s *versionServer) server() dbconn.Server[int] {
	return dbconn.Server[int]{
		Query: func(context.Context) (int, error) {
			n := int(s.queries.Add(1))
			v := s.answers[min(n, len(s.answers))-1]
			if v == 0 {
				return 0, errQuery
			}
			return v, nil
		},
		Record: func(v int) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.recorded = append(s.recorded, v)
		},
		Check: func(v int) error {
			if v < 10 {
				return errOld
			}
			return nil
		},
	}
}

func TestVersion_Get(t *testing.T) {
	type call struct {
		canceled bool
		want     int
		wantErr  error
	}
	tests := []struct {
		name         string
		answers      []int
		calls        []call
		wantQueries  int32
		wantRecorded []int
	}{
		{
			name:         "kept version",
			answers:      []int{15, 16},
			calls:        []call{{want: 15}, {want: 15}, {want: 15}},
			wantQueries:  1,
			wantRecorded: []int{15},
		},
		{
			name:         "failed query is not kept",
			answers:      []int{0, 15},
			calls:        []call{{wantErr: errQuery}, {want: 15}, {want: 15}},
			wantQueries:  2,
			wantRecorded: []int{15},
		},
		{
			name:         "rejected version is kept",
			answers:      []int{9, 15},
			calls:        []call{{want: 9, wantErr: errOld}, {want: 9, wantErr: errOld}},
			wantQueries:  1,
			wantRecorded: []int{9},
		},
		{
			name:    "canceled context",
			answers: []int{15},
			calls: []call{{canceled: true, wantErr: context.Canceled},
				{want: 15}, {canceled: true, wantErr: context.Canceled}},
			wantQueries:  1,
			wantRecorded: []int{15},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &versionServer{answers: tt.answers}
			k := dbconn.NewVersion(s.server())
			for i, c := range tt.calls {
				ctx, cancel := context.WithCancel(context.Background())
				if c.canceled {
					cancel()
				}
				got, err := k.Get(ctx)
				cancel()
				if got != c.want || !errors.Is(err, c.wantErr) {
					t.Errorf("call %d: Version.Get() = %d, %v, want %d, %v", i, got, err,
						c.want, c.wantErr)
				}
			}
			if got := s.queries.Load(); got != tt.wantQueries {
				t.Errorf("queries = %d, want %d", got, tt.wantQueries)
			}
			if len(s.recorded) != len(tt.wantRecorded) {
				t.Fatalf("recorded = %v, want %v", s.recorded, tt.wantRecorded)
			}
			for i := range s.recorded {
				if s.recorded[i] != tt.wantRecorded[i] {
					t.Errorf("recorded = %v, want %v", s.recorded, tt.wantRecorded)
				}
			}
		})
	}
}

func TestVersion_Get_concurrent(t *testing.T) {
	s := &versionServer{answers: []int{15}}
	k := dbconn.NewVersion(s.server())
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, err := k.Get(context.Background()); got != 15 || err != nil {
				t.Errorf("Version.Get() = %d, %v, want 15", got, err)
			}
		})
	}
	wg.Wait()
	if got := s.queries.Load(); got != 1 {
		t.Errorf("queries = %d, want 1", got)
	}
	if len(s.recorded) != 1 {
		t.Errorf("recorded = %v, want one record", s.recorded)
	}
}
