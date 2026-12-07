// cspell:ignore conninfo dbname isspace libpq passfile pgconn pgpass sslmode

package pgconn_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

func TestConfig_ConnString(t *testing.T) {
	passfile := pgconn.WithPassfile("/var/tmp/run/pgpass")
	tests := []struct {
		name    string
		c       pgconn.Config
		opts    []pgconn.Option
		want    string
		wantErr string
	}{
		{
			name: "defaults",
			opts: []pgconn.Option{passfile, pgconn.WithDatabase("postgres")},
			want: "host='/var/run/postgresql' port='5432' dbname='postgres' " +
				"passfile='/var/tmp/run/pgpass' application_name='mega-doub'",
		},
		{
			name: "every field, no password",
			c: pgconn.Config{Host: ptr("db.example.com"), Port: ptr(5433),
				User: ptr("back up"), Password: "env:PGCONN_TEST_PASSWORD",
				SSLMode: ptr("verify-full")},
			opts: []pgconn.Option{passfile, pgconn.WithDatabase(`it's a\b`)},
			want: `host='db.example.com' port='5433' user='back up' ` +
				`sslmode='verify-full' dbname='it\'s a\\b' ` +
				`passfile='/var/tmp/run/pgpass' application_name='mega-doub'`,
		},
		{
			name: "address of the tunnel and empty user",
			c:    pgconn.Config{User: ptr("")},
			opts: []pgconn.Option{pgconn.WithAddress("/var/tmp/run/tunnel", 6432),
				passfile},
			want: "host='/var/tmp/run/tunnel' port='6432' user='' " +
				"passfile='/var/tmp/run/pgpass' application_name='mega-doub'",
		},
		{name: "no passfile", wantErr: "passfile is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.c.ConnString(tt.opts...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("Config.ConnString() error = %v, want %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Config.ConnString() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Config.ConnString() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestConfig_ConnString_parse(t *testing.T) {
	values := []string{"a b", "it's", `a\b`, `\'`, "tab\there", "line\nbreak",
		"a=b", "x' host='evil"}
	for _, value := range values {
		t.Run(value, func(t *testing.T) {
			c := pgconn.Config{Host: ptr(value), User: ptr(value), SSLMode: ptr(value)}
			got, err := c.ConnString(pgconn.WithPassfile(value),
				pgconn.WithDatabase("db "+value))
			if err != nil {
				t.Fatalf("Config.ConnString() error = %v", err)
			}
			want := map[string]string{"host": value, "port": "5432", "user": value,
				"dbname": "db " + value, "sslmode": value, "passfile": value,
				"application_name": "mega-doub"}
			if parsed := parseConnString(t, got); !maps.Equal(parsed, want) {
				t.Errorf("parsed %s = %v, want %v", got, parsed, want)
			}
		})
	}
}

// parseConnString parses a connection string as conninfo_parse of libpq does: a key, =
// with optional spaces around and a value, either plain up to a space or in single
// quotes; a backslash takes the next character as it is in both.
func parseConnString(t *testing.T, s string) map[string]string {
	t.Helper()
	got := map[string]string{}
	i := 0
	skipSpaces := func() {
		for i < len(s) && isSpace(s[i]) {
			i++
		}
	}
	for {
		skipSpaces()
		if i == len(s) {
			return got
		}
		start := i
		for i < len(s) && s[i] != '=' && !isSpace(s[i]) {
			i++
		}
		key := s[start:i]
		skipSpaces()
		if i == len(s) || s[i] != '=' {
			t.Fatalf("no = after %q in %q", key, s)
		}
		i++
		skipSpaces()
		quoted := i < len(s) && s[i] == '\''
		if quoted {
			i++
		}
		var value strings.Builder
		for {
			if i == len(s) {
				if quoted {
					t.Fatalf("unterminated quoted string in %q", s)
				}
				break
			}
			c := s[i]
			if !quoted && isSpace(c) {
				break
			}
			i++
			if quoted && c == '\'' {
				break
			}
			if c == '\\' && i < len(s) {
				c = s[i]
				i++
			}
			value.WriteByte(c)
		}
		got[key] = value.String()
	}
}

// isSpace tells whether b is a space for isspace of C.
func isSpace(b byte) bool {
	return strings.IndexByte(" \t\n\v\f\r", b) >= 0
}
