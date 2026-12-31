// cspell:ignore mysqlconn

package mysqlconn_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

func TestConfig_Session(t *testing.T) {
	tests := []struct {
		name      string
		c         mysqlconn.Config
		opts      []mysqlconn.Option
		wantErr   string
		wantDial  error
		wantDials [][2]string
	}{
		{name: "default socket", wantErr: "connect: ", wantDial: errDial,
			wantDials: [][2]string{{"unix", mysqlconn.DefaultHost}}},
		{
			name: "run_on local dials through the target without a local transport",
			c: mysqlconn.Config{Host: ptr("db.internal"), Port: ptr(3307),
				RunOn: ptr(mysqlconn.RunOnLocal)},
			wantErr: "connect: ", wantDial: errDial,
			wantDials: [][2]string{{"tcp", "db.internal:3307"}},
		},
		{name: "no resolver", c: mysqlconn.Config{Password: "test:pw"},
			wantErr: "secret resolver is required for password"},
		{name: "resolver fails", c: mysqlconn.Config{Password: "test:pw"},
			opts:    []mysqlconn.Option{mysqlconn.WithSecrets(mapResolver{})},
			wantErr: "resolve password: unknown reference"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := &dialTransport{Transport: transport.NewLocal(), err: errDial}
			rec := &logRecorder{}
			opts := append([]mysqlconn.Option{mysqlconn.WithTransport(target),
				mysqlconn.WithLogger(rec.logger())}, tt.opts...)
			s, err := tt.c.Session(context.Background(), opts...)
			if s != nil || err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
				t.Fatalf("Config.Session() = %v, %v, want an error with prefix %q", s, err,
					tt.wantErr)
			}
			if tt.wantDial != nil && !errors.Is(err, tt.wantDial) {
				t.Errorf("Config.Session() error = %v, want %v in it", err, tt.wantDial)
			}
			if got := target.recorded(); !slices.Equal(got, tt.wantDials) {
				t.Errorf("Dial calls = %v, want %v", got, tt.wantDials)
			}
			if got := len(rec.records(t, "mysql server")); got != 0 {
				t.Errorf("mysql server records = %d, want 0", got)
			}
		})
	}
}

func TestConfig_Session_noTransport(t *testing.T) {
	s, err := mysqlconn.Config{}.Session(context.Background())
	if s != nil || err == nil || err.Error() != "transport is required" {
		t.Errorf("Config.Session() = %v, %v, want error %q", s, err,
			"transport is required")
	}
}

func TestConfig_Session_cancel(t *testing.T) {
	server, accepted := silentServer(t, shortTempDir(t))
	target := noDeadlineTransport{&dialTransport{Transport: transport.NewLocal(),
		server: server}}
	// The deadline only ends a test whose server never accepts: the cancellation must
	// come first.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		// The driver waits for the greeting of the server, which never comes.
		<-accepted
		cancel()
	}()
	s, err := mysqlconn.Config{}.Session(ctx, mysqlconn.WithTransport(target))
	if s != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("Config.Session() = %v, %v, want context.Canceled", s, err)
	}
}
