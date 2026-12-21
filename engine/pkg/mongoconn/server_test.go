// cspell:ignore mongoconn

package mongoconn_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/mask"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// openPassword is the resolved password of the tests of Open.
const openPassword = "open-test-password-1"

// spacePassword is a resolved password with white space in the tests of Open.
const spacePassword = "open test password 2"

// schemePassword is a resolved password that is a part of the scheme of a MongoDB URI in
// the tests of Open.
const schemePassword = "mongo"

// closedAddress is an address of loopback where no server listens.
const closedAddress = "127.0.0.1:1" // DevSkim: ignore DS162092

// errOpenDial is the cause of the error of every Dial of dialRecorder.
var errOpenDial = errors.New("dial refused by the test")

// dialUser and dialApp are the ends of the URI in the error of dialRecorder.Dial.
const (
	dialUser = "dial-uri-head"
	dialApp  = "dial-uri-tail"
)

// dialRecorder is the transport of the target in the tests of Open: its kind is set by
// the test, it records every Dial and refuses it.
type dialRecorder struct {
	transport.Transport
	kind string
	// password is the password in the errors of Dial.
	password string
	mu       sync.Mutex
	dials    []string
}

// newDialRecorder returns a dialRecorder of the kind.
func newDialRecorder(kind string) *dialRecorder {
	return &dialRecorder{Transport: transport.NewLocal(), kind: kind,
		password: openPassword}
}

// Kind returns the kind of the test.
func (d *dialRecorder) Kind() string {
	return d.kind
}

// Dial records network and address and fails.
func (d *dialRecorder) Dial(_ context.Context, network, address string) (net.Conn,
	error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dials = append(d.dials, network+" "+address)
	// The error holds the password alone and in a URI, as the error of a transport may;
	// the URI starts with dialUser and ends with dialApp.
	return nil, fmt.Errorf("%w: password %s, mongodb://%s:%s@%s/?appName=%s",
		errOpenDial, d.password, dialUser, d.password, address, dialApp)
}

// dialed returns the distinct dialed pairs of network and address, sorted.
func (d *dialRecorder) dialed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := slices.Clone(d.dials)
	slices.Sort(out)
	return slices.Compact(out)
}

// silentServer listens on a free port of loopback, accepts every connection and reads
// from it without an answer. It returns the address; the listener and the connections
// close after the test.
func silentServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0") // DevSkim: ignore DS162092
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			go func() { _, _ = io.Copy(io.Discard, conn) }()
		}
	}()
	return ln.Addr().String()
}

func TestConfig_Open(t *testing.T) {
	uri := "mongodb://backup:" + openPassword +
		"@db1.internal:27017/?authSource=admin&replicaSet=rs0"
	secrets := mongoconn.WithSecrets(mapResolver{"test:pw": openPassword,
		"test:pw-space": spacePassword, "test:pw-scheme": schemePassword,
		"test:uri": uri})
	t.Run("no transport", func(t *testing.T) {
		t.Parallel()
		_, err := mongoconn.Config{}.Open(context.Background())
		if err == nil || err.Error() != "transport is required" {
			t.Errorf("Open() error = %v, want transport is required", err)
		}
	})
	t.Run("error of Build", func(t *testing.T) {
		t.Parallel()
		tr := newDialRecorder(transport.KindSSH)
		_, err := mongoconn.Config{URI: "test:uri"}.Open(context.Background(),
			mongoconn.WithTransport(tr))
		want := "secret resolver is required for password and uri"
		if err == nil || err.Error() != want {
			t.Errorf("Open() error = %v, want %q", err, want)
		}
		if got := tr.dialed(); len(got) != 0 {
			t.Errorf("Dial calls = %v, want none", got)
		}
	})

	tests := []struct {
		name string
		c    mongoconn.Config
		kind string
		// password is the resolved password of the fields, openPassword when empty.
		password string
		prefix   string
		dials    []string
	}{
		{
			name: "tunnel dials every host through the transport",
			c: mongoconn.Config{Hosts: []string{"db1.internal:27017", "db2.internal:27018"},
				ReplicaSet: ptr("rs0"), User: ptr("backup"), Password: "test:pw",
				ReadPreference: ptr("primaryPreferred")},
			kind: transport.KindSSH,
			prefix: "mongo connect mongodb://backup@db1.internal:27017,db2.internal:27018/" +
				"?authSource=admin&replicaSet=rs0&readPreference=primaryPreferred " +
				"through tunnel: ",
			dials: []string{"tcp db1.internal:27017", "tcp db2.internal:27018"},
		},
		{
			name: "tunnel with uri",
			c:    mongoconn.Config{URI: "test:uri"},
			kind: transport.KindSSH,
			prefix: "mongo connect mongodb://backup@db1.internal:27017/" +
				"?authSource=admin&replicaSet=rs0&readPreference=secondary through tunnel: ",
			dials: []string{"tcp db1.internal:27017"},
		},
		{
			name: "tunnel with the transport local",
			c: mongoconn.Config{Hosts: []string{"db1.internal:27017"}, User: ptr("backup"),
				Password: "test:pw", Through: ptr(mongoconn.ThroughTunnel)},
			kind: transport.KindLocal,
			prefix: "mongo connect mongodb://backup@db1.internal:27017/" +
				"?authSource=admin&readPreference=secondary through tunnel: ",
			dials: []string{"tcp db1.internal:27017"},
		},
		{
			name: "tunnel with white space in the password",
			c: mongoconn.Config{Hosts: []string{"db1.internal:27017"}, User: ptr("backup"),
				Password: "test:pw-space"},
			kind:     transport.KindSSH,
			password: spacePassword,
			prefix: "mongo connect mongodb://backup@db1.internal:27017/" +
				"?authSource=admin&readPreference=secondary through tunnel: ",
			dials: []string{"tcp db1.internal:27017"},
		},
		{
			name: "tunnel with the password in the scheme",
			c: mongoconn.Config{Hosts: []string{"db1.internal:27017"}, User: ptr("backup"),
				Password: "test:pw-scheme"},
			kind:     transport.KindSSH,
			password: schemePassword,
			prefix: "mongo connect mongodb://backup@db1.internal:27017/" +
				"?authSource=admin&readPreference=secondary through tunnel: ",
			dials: []string{"tcp db1.internal:27017"},
		},
		{
			name: "direct does not use the transport",
			c: mongoconn.Config{Hosts: []string{closedAddress}, User: ptr("backup"),
				Password: "test:pw", Through: ptr(mongoconn.ThroughDirect)},
			kind: transport.KindSSH,
			prefix: "mongo connect mongodb://backup@" + closedAddress +
				"/?authSource=admin&readPreference=secondary through direct: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tr := newDialRecorder(tt.kind)
			if tt.password != "" {
				tr.password = tt.password
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			srv, err := tt.c.Open(ctx, mongoconn.WithTransport(tr), secrets)
			if err == nil {
				_ = srv.Close(context.Background())
				t.Fatal("Open() error = nil, want the error of Ping")
			}
			if !strings.HasPrefix(err.Error(), tt.prefix) {
				t.Errorf("Open() error = %q, want prefix %q", err, tt.prefix)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Open() error = %v, want context.DeadlineExceeded", err)
			}
			rest := strings.TrimPrefix(err.Error(), tt.prefix)
			if strings.Contains(rest, tr.password) {
				t.Errorf("Open() error %q holds the password", err)
			}
			if len(tt.dials) > 0 && (!strings.Contains(rest, mask.Masked) ||
				strings.Contains(rest, "mongodb://") || strings.Contains(rest, dialUser) ||
				strings.Contains(rest, dialApp)) {
				t.Errorf("Open() error %q, want the URI of the error of Dial hidden", err)
			}
			if got := tr.dialed(); !slices.Equal(got, tt.dials) {
				t.Errorf("Dial calls = %v, want %v", got, tt.dials)
			}
		})
	}

	t.Run("server that never answers", func(t *testing.T) {
		t.Parallel()
		c := mongoconn.Config{Hosts: []string{silentServer(t)},
			Through: ptr(mongoconn.ThroughDirect)}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		start := time.Now()
		_, err := c.Open(ctx, mongoconn.WithTransport(newDialRecorder(transport.KindSSH)))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Open() error = %v, want context.DeadlineExceeded", err)
		}
		// The deadline of Ping, the limit of the disconnection and a margin.
		if d := time.Since(start); d > 15*time.Second {
			t.Errorf("Open() returned after %v, want within 15s", d)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c := mongoconn.Config{Hosts: []string{"db1.internal:27017"}}
		_, err := c.Open(ctx, mongoconn.WithTransport(newDialRecorder(transport.KindSSH)))
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Open() error = %v, want context.Canceled", err)
		}
	})
}
