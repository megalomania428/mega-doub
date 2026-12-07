// cspell:ignore pgconn pgx psql sslmode

package pgconn_test

import (
	"reflect"
	"slices"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

// holder embeds the fields as a type of a source does; its own field must stay in the
// output of the dump together with the keys of Config.
type holder struct {
	ID            string `yaml:"id"`
	pgconn.Config `yaml:",inline"`
}

func ptr[T any](v T) *T {
	return &v
}

// full sets every field.
func full() pgconn.Config {
	return pgconn.Config{
		BinDir:   ptr("/usr/lib/postgresql/18/bin"),
		Host:     ptr("db.example.com"),
		Port:     ptr(5433),
		User:     ptr("backup"),
		Password: "env:PGCONN_TEST_PASSWORD",
		SSLMode:  ptr("verify-full"),
		RunOn:    ptr("local"),
		RunAs:    ptr("postgres"),
		Client:   ptr("pgx"),
	}
}

func TestConfig_decode(t *testing.T) {
	tests := []struct {
		name string
		text string
		want pgconn.Config
	}{
		{name: "absent keys", text: "{}\n"},
		{
			name: "null",
			text: "bin_dir: null\nhost: null\nport: null\nuser: null\npassword: null\n" +
				"sslmode: null\nrun_on: null\nrun_as: null\nclient: null\n",
		},
		{
			name: "all fields",
			text: "bin_dir: /usr/lib/postgresql/18/bin\nhost: db.example.com\n" +
				"port: 5433\nuser: backup\npassword: env:PGCONN_TEST_PASSWORD\n" +
				"sslmode: verify-full\nrun_on: local\nrun_as: postgres\nclient: pgx\n",
			want: full(),
		},
		{
			name: "empty values are kept",
			text: "bin_dir: ''\nhost: ''\nport: 0\nuser: ''\nsslmode: ''\nrun_on: ''\n" +
				"run_as: ''\nclient: ''\n",
			want: pgconn.Config{BinDir: ptr(""), Host: ptr(""), Port: ptr(0),
				User: ptr(""), SSLMode: ptr(""), RunOn: ptr(""), RunAs: ptr(""),
				Client: ptr("")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got holder
			err := yaml.Load([]byte(tt.text), &got, yaml.WithKnownFields())
			if err != nil {
				t.Fatalf("yaml.Load() error = %v", err)
			}
			if !reflect.DeepEqual(got.Config, tt.want) {
				t.Errorf("decoded = %#v, want %#v", got.Config, tt.want)
			}
		})
	}
}

func TestConfig_Effective(t *testing.T) {
	tests := []struct {
		name string
		c    pgconn.Config
		want pgconn.Config
	}{
		{
			name: "defaults",
			want: pgconn.Config{Host: ptr("/var/run/postgresql"), Port: ptr(5432),
				RunOn: ptr("target"), Client: ptr("psql")},
		},
		{name: "set values", c: full(), want: full()},
		{
			name: "explicit zero port and empty strings",
			c:    pgconn.Config{Host: ptr(""), Port: ptr(0), RunOn: ptr(""), Client: ptr("")},
			want: pgconn.Config{Host: ptr(""), Port: ptr(0), RunOn: ptr(""),
				Client: ptr("")},
		},
		{
			name: "fields without defaults stay",
			c: pgconn.Config{BinDir: ptr("/opt/pg/bin"), User: ptr(""),
				Password: "plain:x", SSLMode: ptr("require"), RunAs: ptr("postgres")},
			want: pgconn.Config{BinDir: ptr("/opt/pg/bin"), Host: ptr("/var/run/postgresql"),
				Port: ptr(5432), User: ptr(""), Password: "plain:x",
				SSLMode: ptr("require"), RunOn: ptr("target"), RunAs: ptr("postgres"),
				Client: ptr("psql")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Effective(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Effective() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Effective_dump(t *testing.T) {
	out, err := yaml.Dump(holder{ID: "own", Config: pgconn.Config{}.Effective()})
	if err != nil {
		t.Fatalf("yaml.Dump() error = %v", err)
	}
	var keys map[string]any
	if err := yaml.Load(out, &keys); err != nil {
		t.Fatalf("yaml.Load() error = %v", err)
	}
	got := make([]string, 0, len(keys))
	for k := range keys {
		got = append(got, k)
	}
	slices.Sort(got)
	if want := []string{"client", "host", "id", "port", "run_on"}; !slices.Equal(got, want) {
		t.Errorf("keys of %q = %v, want %v", out, got, want)
	}
	if keys["id"] != "own" {
		t.Errorf("id of %q = %v, want own", out, keys["id"])
	}
	var back holder
	if err := yaml.Load(out, &back, yaml.WithKnownFields()); err != nil {
		t.Fatalf("yaml.Load() error = %v", err)
	}
	if back.ID != "own" {
		t.Errorf("loaded back id = %q, want own", back.ID)
	}
	if want := (pgconn.Config{}).Effective(); !reflect.DeepEqual(back.Config, want) {
		t.Errorf("loaded back = %#v, want %#v", back.Config, want)
	}
}
