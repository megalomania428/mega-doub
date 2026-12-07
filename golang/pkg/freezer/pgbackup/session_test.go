// cspell:ignore jackc pgbackup pgconn pgsql pgx pgxconn postgresql

package pgbackup

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"

	pgxconn "github.com/jackc/pgx/v5/pgconn"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// errDial is the error of Dial of refuseTransport.
var errDial = errors.New("dial refused by the test")

// refuseTransport is a transport of the target whose Dial records its arguments and
// fails with errDial.
type refuseTransport struct {
	transport.Transport
	mu    sync.Mutex
	dials []string
}

// Dial records network and address and fails.
func (r *refuseTransport) Dial(_ context.Context, network,
	address string) (net.Conn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dials = append(r.dials, network+" "+address)
	return nil, errDial
}

func Test_connConfig(t *testing.T) {
	t.Setenv("FAKE_PGBACKUP_PASSWORD", "fake-secret-1")
	cfg := pgconn.Config{Password: "env:FAKE_PGBACKUP_PASSWORD"}
	pc, err := connConfig(context.Background(), cfg, &refuseTransport{},
		secret.New(secret.VaultOptions{}))
	if err != nil {
		t.Fatalf("connConfig() error = %v", err)
	}
	wantParams := map[string]string{"statement_timeout": "0",
		"idle_session_timeout": "0", "tcp_keepalives_idle": "60",
		"tcp_keepalives_interval": "10", "tcp_keepalives_count": "6"}
	for key, want := range wantParams {
		if got := pc.RuntimeParams[key]; got != want {
			t.Errorf("RuntimeParams[%q] = %q, want %q", key, got, want)
		}
	}
	if _, ok := pc.RuntimeParams["transaction_timeout"]; ok {
		t.Error("RuntimeParams has transaction_timeout, servers before 17 refuse it")
	}
	if got := pc.RuntimeParams["application_name"]; got != pgconn.AppName {
		t.Errorf("RuntimeParams[application_name] = %q, want %q", got, pgconn.AppName)
	}
	if pc.Database != "postgres" || pc.Password != "fake-secret-1" {
		t.Errorf("connConfig() database %q, password set %v, want postgres and the "+
			"resolved password", pc.Database, pc.Password == "fake-secret-1")
	}
}

func Test_pgxOpener(t *testing.T) {
	t.Setenv("FAKE_PGBACKUP_PASSWORD", "fake-secret-2")
	tr := &refuseTransport{}
	open := pgxOpener(pgconn.Config{Password: "env:FAKE_PGBACKUP_PASSWORD"}, tr,
		secret.New(secret.VaultOptions{}))
	s, err := open(context.Background())
	if err == nil {
		_ = s.close()
		t.Fatal("open() error = nil, want the error of Dial")
	}
	if !errors.Is(err, errDial) {
		t.Errorf("open() error = %v, want errors.Is errDial", err)
	}
	if strings.Contains(err.Error(), "fake-secret-2") {
		t.Errorf("open() error %q holds the password", err)
	}
	var ce *pgxconn.ConnectError
	if errors.As(err, &ce) {
		t.Error("open() error holds *pgconn.ConnectError with the password in Config")
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	want := "unix /var/run/postgresql/.s.PGSQL.5432"
	if len(tr.dials) == 0 || tr.dials[0] != want {
		t.Errorf("dials = %q, want first %q", tr.dials, want)
	}
}
