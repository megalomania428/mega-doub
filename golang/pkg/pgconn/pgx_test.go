// cspell:ignore jackc pgconn pgpass PGAPPNAME PGCONNECT PGDATABASE PGHOST PGPASSFILE
// cspell:ignore PGPASSWORD PGPORT PGSERVICE PGSERVICEFILE PGSSLCERT PGSSLKEY PGSSLMODE
// cspell:ignore PGSSLPASSWORD PGSSLROOTCERT PGTARGETSESSIONATTRS PGUSER pgx sslmode

package pgconn_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

// neutralizePGEnv empties the PG variables that pgx reads and points the password file
// and the service file to files that do not exist.
func neutralizePGEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"PGHOST", "PGPORT", "PGDATABASE", "PGUSER",
		"PGPASSWORD", "PGSERVICE", "PGSSLMODE", "PGSSLCERT", "PGSSLKEY",
		"PGSSLROOTCERT", "PGSSLPASSWORD", "PGAPPNAME", "PGCONNECT_TIMEOUT",
		"PGTARGETSESSIONATTRS"} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	t.Setenv("PGPASSFILE", filepath.Join(dir, "no-pgpass"))
	t.Setenv("PGSERVICEFILE", filepath.Join(dir, "no-service"))
}

func TestConfig_PgxConfig(t *testing.T) {
	neutralizePGEnv(t)
	secrets := pgconn.WithSecrets(mapResolver{"test:pw": testPassword})
	target := pgconn.WithTransport(newDialTransport("", errDial))
	tests := []struct {
		name         string
		c            pgconn.Config
		opts         []pgconn.Option
		wantErr      string
		noConnString bool
		check        func(t *testing.T, cfg *pgx.ConnConfig)
	}{
		{
			name:    "no transport",
			wantErr: "transport is required",
		},
		{
			name: "all fields",
			c: pgconn.Config{Host: ptr("/run/pg"), Port: ptr(5433), User: ptr("backup"),
				SSLMode: ptr("disable"), Password: "test:pw"},
			opts: []pgconn.Option{target, secrets, pgconn.WithDatabase("postgres")},
			check: func(t *testing.T, cfg *pgx.ConnConfig) {
				if cfg.Host != "/run/pg" || cfg.Port != 5433 || cfg.User != "backup" ||
					cfg.Database != "postgres" {
					t.Errorf("host, port, user, database = %q, %d, %q, %q", cfg.Host,
						cfg.Port, cfg.User, cfg.Database)
				}
				if cfg.Password != testPassword {
					t.Errorf("Password = %q, want the resolved password", cfg.Password)
				}
				if cfg.TLSConfig != nil {
					t.Errorf("TLSConfig = %v, want nil", cfg.TLSConfig)
				}
				if got := cfg.RuntimeParams["application_name"]; got != "mega-doub" {
					t.Errorf("application_name = %q, want mega-doub", got)
				}
				if len(cfg.Fallbacks) != 0 {
					t.Errorf("Fallbacks = %v, want none", cfg.Fallbacks)
				}
			},
		},
		{
			name:    "password without a resolver",
			c:       pgconn.Config{Password: "test:pw"},
			opts:    []pgconn.Option{target},
			wantErr: "secret resolver is required for password",
		},
		{
			name:    "resolver fails",
			c:       pgconn.Config{Password: "test:missing"},
			opts:    []pgconn.Option{target, secrets},
			wantErr: "resolve password:",
		},
		{
			name:    "invalid sslmode of a network host",
			c:       pgconn.Config{Host: ptr("db.internal"), SSLMode: ptr("bogus")},
			opts:    []pgconn.Option{target},
			wantErr: "parse pgx configuration:", noConnString: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := tt.c.PgxConfig(context.Background(), tt.opts...)
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("Config.PgxConfig() error = %v, want prefix %q", err,
						tt.wantErr)
				}
				if strings.Contains(err.Error(), testPassword) {
					t.Errorf("the error %q holds the password", err)
				}
				if tt.noConnString && (strings.Contains(err.Error(), "'") ||
					strings.Contains(err.Error(), "host=")) {
					t.Errorf("the error %q holds the connection string", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Config.PgxConfig() error = %v", err)
			}
			tt.check(t, cfg)
		})
	}

	t.Run("lookup and dial", func(t *testing.T) {
		tr := newDialTransport("", errDial)
		cfg, err := pgconn.Config{}.PgxConfig(context.Background(),
			pgconn.WithTransport(tr))
		if err != nil {
			t.Fatalf("Config.PgxConfig() error = %v", err)
		}
		hosts, err := cfg.LookupFunc(context.Background(), "db.internal")
		if err != nil || !slices.Equal(hosts, []string{"db.internal"}) {
			t.Errorf("LookupFunc() = %v, %v, want [db.internal]", hosts, err)
		}
		if _, err := cfg.DialFunc(context.Background(), "tcp", "db.internal:1"); !errors.Is(
			err, errDial) {
			t.Errorf("DialFunc() error = %v, want the error of Dial", err)
		}
		if got := tr.recorded(); !slices.Equal(got, [][2]string{{"tcp", "db.internal:1"}}) {
			t.Errorf("Dial calls = %v, want [tcp db.internal:1]", got)
		}
	})

	connects := []struct {
		name string
		host string
		want [][2]string
	}{
		{"unix host", "/run/pg", [][2]string{{"unix", "/run/pg/.s.PGSQL.5433"}}},
		{"network host", "db.internal", [][2]string{{"tcp", "db.internal:5433"}}},
	}
	for _, tt := range connects {
		t.Run("connect to a "+tt.name, func(t *testing.T) {
			tr := newDialTransport("", errDial)
			c := pgconn.Config{Host: &tt.host, Port: ptr(5433), SSLMode: ptr("disable"),
				Password: "test:pw"}
			cfg, err := c.PgxConfig(context.Background(), pgconn.WithTransport(tr), secrets,
				pgconn.WithDatabase("postgres"))
			if err != nil {
				t.Fatalf("Config.PgxConfig() error = %v", err)
			}
			_, err = pgx.ConnectConfig(context.Background(), cfg)
			if err == nil {
				t.Fatal("pgx.ConnectConfig() error = nil, want the error of Dial")
			}
			if got := tr.recorded(); !slices.Equal(got, tt.want) {
				t.Errorf("Dial calls = %v, want %v", got, tt.want)
			}
			if strings.Contains(err.Error(), testPassword) {
				t.Errorf("the error holds the password: %v", err)
			}
		})
	}
}
