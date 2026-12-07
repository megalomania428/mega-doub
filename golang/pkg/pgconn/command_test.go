// cspell:ignore pgconn PGAPPNAME PGDATABASE PGHOST PGHOSTADDR PGPASSWORD PGPORT
// cspell:ignore PGSSLMODE PGUSER pgx psql

package pgconn_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// testPassword is the resolved password; no other value of the tests holds it.
const testPassword = "fake-pg-password"

// errUnknownReference is the error of mapResolver for a reference it does not hold.
var errUnknownReference = errors.New("unknown reference")

// mapResolver resolves the test references from the map.
type mapResolver map[secret.Ref]string

func (m mapResolver) Resolve(_ context.Context, ref secret.Ref) (secret.Value, error) {
	value, ok := m[ref]
	if !ok {
		return secret.Value{}, errUnknownReference
	}
	return secret.NewValue(value), nil
}

func TestConfig_Command(t *testing.T) {
	secrets := pgconn.WithSecrets(mapResolver{"test:pw": testPassword})
	tests := []struct {
		name    string
		c       pgconn.Config
		program string
		opts    []pgconn.Option
		want    transport.Cmd
		wantErr string
		wantIs  error
	}{
		{
			name:    "defaults",
			program: "psql",
			opts: []pgconn.Option{pgconn.WithArgs("-X", "-c", "select 1"),
				pgconn.WithDatabase("postgres")},
			want: transport.Cmd{Path: "psql", Args: []string{"-X", "-c", "select 1"},
				Env: []string{"PGHOST=/var/run/postgresql", "PGPORT=5432",
					"PGHOSTADDR=", "PGDATABASE=postgres", "PGAPPNAME=mega-doub"}},
		},
		{
			name: "every field with password",
			c: pgconn.Config{BinDir: ptr("/usr/lib/postgresql/18/bin"),
				Host: ptr("db.example.com"), Port: ptr(5433), User: ptr("backup"),
				Password: "test:pw", SSLMode: ptr("require"), RunAs: ptr("postgres"),
				Client: ptr("pgx")},
			program: "pg_dump",
			opts: []pgconn.Option{secrets, pgconn.WithDatabase("app"),
				pgconn.WithArgs("--format=custom")},
			want: transport.Cmd{Path: "/usr/lib/postgresql/18/bin/pg_dump",
				Args: []string{"--format=custom"}, User: "postgres",
				Env: []string{"PGHOST=db.example.com", "PGPORT=5433", "PGHOSTADDR=",
					"PGUSER=backup", "PGSSLMODE=require", "PGPASSWORD=" + testPassword, "PGDATABASE=app",
					"PGAPPNAME=mega-doub"}},
		},
		{
			name: "address of the tunnel",
			c:    pgconn.Config{Host: ptr("db.example.com"), Port: ptr(5433)},
			opts: []pgconn.Option{
				pgconn.WithAddress("/var/tmp/run/mega-doub-tunnel-1", 6432)},
			program: "psql",
			want: transport.Cmd{Path: "psql", Env: []string{
				"PGHOST=/var/tmp/run/mega-doub-tunnel-1", "PGPORT=6432", "PGHOSTADDR=",
				"PGAPPNAME=mega-doub"}},
		},
		{
			name:    "database name with an equal sign, a space and a quote",
			program: "pg_dump",
			opts: []pgconn.Option{pgconn.WithDatabase(`db=x host='evil' a b`),
				pgconn.WithArgs("--schema-only")},
			want: transport.Cmd{Path: "pg_dump", Args: []string{"--schema-only"},
				Env: []string{"PGHOST=/var/run/postgresql", "PGPORT=5432",
					"PGHOSTADDR=", `PGDATABASE=db=x host='evil' a b`, "PGAPPNAME=mega-doub"}},
		},
		{
			name:    "empty user and empty database",
			c:       pgconn.Config{User: ptr("")},
			program: "psql",
			opts:    []pgconn.Option{pgconn.WithDatabase(""), nil},
			want: transport.Cmd{Path: "psql", Env: []string{
				"PGHOST=/var/run/postgresql", "PGPORT=5432", "PGHOSTADDR=", "PGUSER=",
				"PGAPPNAME=mega-doub"}},
		},
		{name: "no program", wantErr: "program is required"},
		{
			name:    "password without resolver",
			c:       pgconn.Config{Password: "test:pw"},
			program: "psql",
			wantErr: "secret resolver is required for password",
		},
		{
			name:    "unknown password",
			c:       pgconn.Config{Password: "test:other"},
			program: "psql",
			opts:    []pgconn.Option{secrets},
			wantErr: "resolve password: unknown reference",
			wantIs:  errUnknownReference,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.c.Command(context.Background(), tt.program, tt.opts...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("Config.Command() error = %v, want %s", err, tt.wantErr)
				}
				if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
					t.Errorf("Config.Command() error = %v, is not %v", err, tt.wantIs)
				}
				return
			}
			if err != nil {
				t.Fatalf("Config.Command() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Command() = %#v, want %#v", got, tt.want)
			}
			for _, arg := range append([]string{got.Path, got.User}, got.Args...) {
				if strings.Contains(arg, testPassword) {
					t.Errorf("Config.Command() argument %q holds the password", arg)
				}
			}
		})
	}
}
