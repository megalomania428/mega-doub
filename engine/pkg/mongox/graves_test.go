// cspell:ignore mongox toollog

package mongox

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/mongodb/mongo-tools/common/db"
	toollog "github.com/mongodb/mongo-tools/common/log"
	"github.com/mongodb/mongo-tools/common/options"
)

// refusingDialer counts the dials of the driver and refuses each of them.
type refusingDialer struct {
	calls atomic.Int32
}

func (d *refusingDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	d.calls.Add(1)
	return nil, errors.New("dial refused by the test")
}

func TestNewSessionProvider(t *testing.T) {
	uri, err := options.NewURI("mongodb://127.0.0.1:1/")
	if err != nil {
		t.Fatalf("options.NewURI() error = %v", err)
	}
	dialer := &refusingDialer{}
	opts := options.ToolOptions{
		URI:          uri,
		Connection:   &options.Connection{Timeout: 1, ServerSelectionTimeout: 1},
		GravesDialer: dialer,
		GravesLog:    toollog.NewToolLogger(nil),
	}
	provider, err := db.NewSessionProvider(opts)
	if provider != nil {
		provider.Close()
		t.Error("NewSessionProvider() got a provider, want none")
	}
	if err == nil {
		t.Error("NewSessionProvider() error = nil, want a refused connection")
	}
	if dialer.calls.Load() == 0 {
		t.Error("the dialer of the options was not called")
	}
}
