// cspell:ignore mongoconn

package mongoconn

import (
	"context"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

// TestConfig_Open_disconnect checks that Open disconnects the client after a failed Ping
// and returns even when the disconnection never ends, as with a handshake that never
// ends.
func TestConfig_Open_disconnect(t *testing.T) {
	called := make(chan struct{}, 1)
	release := make(chan struct{})
	disconnectClient = func(*mongo.Client, context.Context) error {
		called <- struct{}{}
		<-release
		return nil
	}
	defer func() {
		disconnectClient = (*mongo.Client).Disconnect
		close(release)
	}()
	direct := ThroughDirect
	c := Config{Hosts: []string{"127.0.0.1:1"}, Through: &direct} // DevSkim: ignore DS162092
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	errs := make(chan error, 1)
	go func() {
		srv, err := c.Open(ctx, WithTransport(transport.NewLocal()))
		if err == nil {
			_ = srv.Close(context.Background())
		}
		errs <- err
	}()
	select {
	case err := <-errs:
		if err == nil {
			t.Error("Open() error = nil, want the error of Ping")
		}
	case <-time.After(time.Second + disconnectTimeout + 5*time.Second):
		t.Fatal("Open() still runs after the wait for the disconnection")
	}
	select {
	case <-called:
	default:
		t.Error("Open() returned without the disconnection of the client")
	}
}
