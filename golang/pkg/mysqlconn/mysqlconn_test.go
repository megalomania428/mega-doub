// cspell:ignore mysqlconn mysqld

package mysqlconn_test

import (
	"reflect"
	"slices"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// holder embeds the fields as a type of a source does; its own field must stay in the
// output of the dump together with the keys of Config.
type holder struct {
	ID               string `yaml:"id"`
	mysqlconn.Config `yaml:",inline"`
}

func ptr[T any](v T) *T {
	return &v
}

// full sets every field.
func full() mysqlconn.Config {
	return mysqlconn.Config{
		BinDir:       ptr("/usr/bin"),
		Host:         ptr("db.example.com"),
		Port:         ptr(3307),
		User:         ptr("backup"),
		Password:     "env:MYSQLCONN_TEST_PASSWORD",
		DefaultsFile: ptr("/root/.my.cnf"),
		RunOn:        ptr("local"),
		RunAs:        ptr("mysql"),
		Client:       ptr("driver"),
	}
}

func TestConfig_decode(t *testing.T) {
	tests := []struct {
		name string
		text string
		want mysqlconn.Config
	}{
		{name: "absent keys", text: "{}\n"},
		{
			name: "null",
			text: "bin_dir: null\nhost: null\nport: null\nuser: null\npassword: null\n" +
				"defaults_file: null\nrun_on: null\nrun_as: null\nclient: null\n",
		},
		{
			name: "all fields",
			text: "bin_dir: /usr/bin\nhost: db.example.com\nport: 3307\nuser: backup\n" +
				"password: env:MYSQLCONN_TEST_PASSWORD\ndefaults_file: /root/.my.cnf\n" +
				"run_on: local\nrun_as: mysql\nclient: driver\n",
			want: full(),
		},
		{
			name: "empty values are kept",
			text: "bin_dir: ''\nhost: ''\nport: 0\nuser: ''\ndefaults_file: ''\n" +
				"run_on: ''\nrun_as: ''\nclient: ''\n",
			want: mysqlconn.Config{BinDir: ptr(""), Host: ptr(""), Port: ptr(0),
				User: ptr(""), DefaultsFile: ptr(""), RunOn: ptr(""), RunAs: ptr(""),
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
		c    mysqlconn.Config
		want mysqlconn.Config
	}{
		{
			name: "defaults",
			want: mysqlconn.Config{Host: ptr("/var/run/mysqld/mysqld.sock"),
				Port: ptr(3306), RunOn: ptr("target"), Client: ptr("mysql")},
		},
		{name: "set values", c: full(), want: full()},
		{
			name: "explicit zero port and empty strings",
			c: mysqlconn.Config{Host: ptr(""), Port: ptr(0), RunOn: ptr(""),
				Client: ptr("")},
			want: mysqlconn.Config{Host: ptr(""), Port: ptr(0), RunOn: ptr(""),
				Client: ptr("")},
		},
		{
			name: "fields without defaults stay",
			c: mysqlconn.Config{BinDir: ptr("/opt/mysql/bin"), User: ptr(""),
				Password: "plain:x", DefaultsFile: ptr("/etc/mysql/backup.cnf"),
				RunAs: ptr("mysql")},
			want: mysqlconn.Config{BinDir: ptr("/opt/mysql/bin"),
				Host: ptr("/var/run/mysqld/mysqld.sock"), Port: ptr(3306), User: ptr(""),
				Password: "plain:x", DefaultsFile: ptr("/etc/mysql/backup.cnf"),
				RunOn: ptr("target"), RunAs: ptr("mysql"), Client: ptr("mysql")},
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
	out, err := yaml.Dump(holder{ID: "own", Config: mysqlconn.Config{}.Effective()})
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
	if want := (mysqlconn.Config{}).Effective(); !reflect.DeepEqual(back.Config, want) {
		t.Errorf("loaded back = %#v, want %#v", back.Config, want)
	}
}
