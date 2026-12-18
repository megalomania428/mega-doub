// cspell:ignore mongoconn TLSCA

package mongoconn_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// holder embeds the fields as a type of a source does; its own field must stay in the
// output of the dump together with the keys of Config.
type holder struct {
	ID               string `yaml:"id"`
	mongoconn.Config `yaml:",inline"`
}

func ptr[T any](v T) *T {
	return &v
}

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

func TestConfig_decode(t *testing.T) {
	tests := []struct {
		name string
		text string
		want mongoconn.Config
	}{
		{name: "absent keys", text: "{}\n"},
		{
			name: "null",
			text: "hosts: null\nuri: null\nreplica_set: null\nthrough: null\n" +
				"user: null\npassword: null\nauth_db: null\ntls: null\ntls_ca: null\n" +
				"read_preference: null\n",
		},
		{
			name: "all fields",
			text: "hosts: [db1:27017, db2:27018]\nuri: env:MONGO_URI\n" +
				"replica_set: rs0\nthrough: tunnel\nuser: backup\n" +
				"password: env:MONGO_PASSWORD\nauth_db: admin\ntls: true\n" +
				"tls_ca: /etc/ssl/certs/mongo-ca.pem\nread_preference: nearest\n",
			want: mongoconn.Config{
				Hosts:          []string{"db1:27017", "db2:27018"},
				URI:            "env:MONGO_URI",
				ReplicaSet:     ptr("rs0"),
				Through:        ptr("tunnel"),
				User:           ptr("backup"),
				Password:       "env:MONGO_PASSWORD",
				AuthDB:         ptr("admin"),
				TLS:            ptr(true),
				TLSCA:          ptr("/etc/ssl/certs/mongo-ca.pem"),
				ReadPreference: ptr("nearest"),
			},
		},
		{
			name: "empty values are kept",
			text: "hosts: []\nreplica_set: ''\nthrough: ''\nuser: ''\nauth_db: ''\n" +
				"tls: false\ntls_ca: ''\nread_preference: ''\n",
			want: mongoconn.Config{
				Hosts:          []string{},
				ReplicaSet:     ptr(""),
				Through:        ptr(""),
				User:           ptr(""),
				AuthDB:         ptr(""),
				TLS:            ptr(false),
				TLSCA:          ptr(""),
				ReadPreference: ptr(""),
			},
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
		c    mongoconn.Config
		want mongoconn.Config
	}{
		{
			name: "empty gets the defaults",
			c:    mongoconn.Config{},
			want: mongoconn.Config{
				Hosts:          []string{mongoconn.DefaultHost},
				AuthDB:         ptr(mongoconn.DefaultAuthDB),
				TLS:            ptr(false),
				ReadPreference: ptr(mongoconn.DefaultReadPreference),
			},
		},
		{
			name: "set values are kept",
			c: mongoconn.Config{
				Hosts:          []string{"db1:1"},
				ReplicaSet:     ptr("rs0"),
				User:           ptr("backup"),
				Password:       "env:MONGO_PASSWORD",
				AuthDB:         ptr("other"),
				TLS:            ptr(true),
				TLSCA:          ptr("/etc/ssl/ca.pem"),
				ReadPreference: ptr("nearest"),
			},
			want: mongoconn.Config{
				Hosts:          []string{"db1:1"},
				ReplicaSet:     ptr("rs0"),
				User:           ptr("backup"),
				Password:       "env:MONGO_PASSWORD",
				AuthDB:         ptr("other"),
				TLS:            ptr(true),
				TLSCA:          ptr("/etc/ssl/ca.pem"),
				ReadPreference: ptr("nearest"),
			},
		},
		{
			name: "empty values are not replaced",
			c: mongoconn.Config{Hosts: []string{}, AuthDB: ptr(""),
				ReadPreference: ptr("")},
			want: mongoconn.Config{Hosts: []string{}, AuthDB: ptr(""), TLS: ptr(false),
				ReadPreference: ptr("")},
		},
		{
			name: "through is not filled",
			c:    mongoconn.Config{Through: ptr("tunnel")},
			want: mongoconn.Config{
				Hosts:          []string{mongoconn.DefaultHost},
				Through:        ptr("tunnel"),
				AuthDB:         ptr(mongoconn.DefaultAuthDB),
				TLS:            ptr(false),
				ReadPreference: ptr(mongoconn.DefaultReadPreference),
			},
		},
		{
			name: "uri stays as it is",
			c:    mongoconn.Config{URI: "env:MONGO_URI", Through: ptr("direct")},
			want: mongoconn.Config{URI: "env:MONGO_URI", Through: ptr("direct")},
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
	tests := []struct {
		name     string
		c        mongoconn.Config
		wantKeys []string
	}{
		{
			name:     "empty",
			c:        mongoconn.Config{},
			wantKeys: []string{"auth_db", "hosts", "id", "read_preference", "tls"},
		},
		{
			name:     "uri with through",
			c:        mongoconn.Config{URI: "env:MONGO_URI", Through: ptr("tunnel")},
			wantKeys: []string{"id", "through", "uri"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			effective := tt.c.Effective()
			out, err := yaml.Dump(holder{ID: "own", Config: effective})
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
			if !slices.Equal(got, tt.wantKeys) {
				t.Errorf("keys of %q = %v, want %v", out, got, tt.wantKeys)
			}
			var back holder
			if err := yaml.Load(out, &back, yaml.WithKnownFields()); err != nil {
				t.Fatalf("yaml.Load() error = %v", err)
			}
			if back.ID != "own" {
				t.Errorf("loaded back id = %q, want own", back.ID)
			}
			if !reflect.DeepEqual(back.Config, effective) {
				t.Errorf("loaded back = %#v, want %#v", back.Config, effective)
			}
		})
	}
}
