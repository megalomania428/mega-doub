// cspell:ignore mongoconn TLSCA Mechan authmechanism

package mongoconn_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/config"
)

// testType is the source type of the tests that embeds the fields as the MongoDB
// sources do.
const testType = "mongoconn-test"

// testSource is the source type testType.
type testSource struct {
	config.SourceBase `yaml:",inline"`
	mongoconn.Config  `yaml:",inline"`
}

// shownSource is the form of testSource in config show.
type shownSource struct {
	config.SourceBase `yaml:",inline"`
	mongoconn.Config  `yaml:",inline"`
}

func (s testSource) Validate() []config.Problem {
	return s.Config.Validate()
}

// MarshalYAML shows the effective fields, as the MongoDB sources do.
func (s testSource) MarshalYAML() (any, error) {
	return shownSource{SourceBase: s.SourceBase, Config: s.Effective()}, nil
}

func init() {
	config.Register(testType, func(node *yaml.Node,
		opts ...yaml.Option) (config.SourceConfig, error) {
		var s testSource
		err := node.Load(&s, opts...)
		return s, err
	})
}

// loadHead is the configuration up to the first target.
const loadHead = "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
	"  password: env:PASSWORD\ntargets:\n"

// loadConfig writes text to a configuration file in a temporary directory and loads it.
func loadConfig(t *testing.T, text string) *config.Loaded {
	t.Helper()
	path := filepath.Join(t.TempDir(), "main.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	return loaded
}

// sourceEntries returns "path: message" of the problems of the sources, sorted.
func sourceEntries(problems []config.Problem) []string {
	var entries []string
	for _, p := range problems {
		if strings.Contains(p.Path, ".sources[") {
			entries = append(entries, p.Path+": "+p.Message)
		}
	}
	slices.Sort(entries)
	return entries
}

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name string
		c    mongoconn.Config
		want []config.Problem
	}{
		{
			name: "defaults",
			c:    mongoconn.Config{},
		},
		{
			name: "all fields valid",
			c: mongoconn.Config{
				Hosts:          []string{"[::1]:27017", "db1:1", "db2.example.com:65535"},
				ReplicaSet:     ptr("rs0"),
				Through:        ptr("direct"),
				User:           ptr("backup"),
				Password:       "env:MONGO_PASSWORD",
				AuthDB:         ptr("admin"),
				TLS:            ptr(true),
				TLSCA:          ptr("/etc/ssl/certs/mongo-ca.pem"),
				ReadPreference: ptr("secondaryPreferred"),
			},
		},
		{
			name: "empty hosts",
			c:    mongoconn.Config{Hosts: []string{}},
			want: []config.Problem{{Path: "hosts", Message: "must not be empty"}},
		},
		{
			name: "host without port",
			c:    mongoconn.Config{Hosts: []string{"db1"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "port 0",
			c:    mongoconn.Config{Hosts: []string{"db1:0"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "port 65536",
			c:    mongoconn.Config{Hosts: []string{"db1:65536"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "empty host",
			c:    mongoconn.Config{Hosts: []string{":27017"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "user info",
			c:    mongoconn.Config{Hosts: []string{"admin@db1:27017"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "scheme",
			c:    mongoconn.Config{Hosts: []string{"mongodb://db1:27017"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "space in host",
			c:    mongoconn.Config{Hosts: []string{"db 1:27017"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "path in host",
			c:    mongoconn.Config{Hosts: []string{"db1/x:27017"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "bracketed host name",
			c:    mongoconn.Config{Hosts: []string{"[db]:27017"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "bracketed IPv4",
			c:    mongoconn.Config{Hosts: []string{"[127.0.0.1]:27017"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "bracketed domain",
			c:    mongoconn.Config{Hosts: []string{"[db1.example.com]:27017"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "bracketed IPv4-mapped IPv6",
			c:    mongoconn.Config{Hosts: []string{"[::ffff:10.0.0.1]:27017"}},
		},
		{
			name: "bracketed IPv6",
			c:    mongoconn.Config{Hosts: []string{"[::1]:27017"}},
		},
		{
			name: "second host is wrong",
			c:    mongoconn.Config{Hosts: []string{"db1:1", "db2"}},
			want: []config.Problem{
				{Path: "hosts[1]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "unknown through",
			c:    mongoconn.Config{Through: ptr("proxy")},
			want: []config.Problem{{Path: "through", Message: "must be one of tunnel, direct"}},
		},
		{
			name: "empty through",
			c:    mongoconn.Config{Through: ptr("")},
			want: []config.Problem{{Path: "through", Message: "must be one of tunnel, direct"}},
		},
		{
			name: "unknown read preference",
			c:    mongoconn.Config{ReadPreference: ptr("any")},
			want: []config.Problem{
				{Path: "read_preference",
					Message: "must be one of primary, primaryPreferred, secondary, secondaryPreferred," +
						" nearest"},
			},
		},
		{
			name: "read preference of another case",
			c:    mongoconn.Config{ReadPreference: ptr("Secondary")},
			want: []config.Problem{
				{Path: "read_preference",
					Message: "must be one of primary, primaryPreferred, secondary, secondaryPreferred," +
						" nearest"},
			},
		},
		{
			name: "empty read preference",
			c:    mongoconn.Config{ReadPreference: ptr("")},
			want: []config.Problem{
				{Path: "read_preference",
					Message: "must be one of primary, primaryPreferred, secondary, secondaryPreferred," +
						" nearest"},
			},
		},
		{
			name: "empty replica set",
			c:    mongoconn.Config{ReplicaSet: ptr("")},
			want: []config.Problem{{Path: "replica_set", Message: "must not be empty"}},
		},
		{
			name: "empty user",
			c:    mongoconn.Config{User: ptr(""), Password: "env:P"},
			want: []config.Problem{{Path: "user", Message: "must not be empty"}},
		},
		{
			name: "empty auth db",
			c:    mongoconn.Config{AuthDB: ptr("")},
			want: []config.Problem{{Path: "auth_db", Message: "must not be empty"}},
		},
		{
			name: "user without password",
			c:    mongoconn.Config{User: ptr("backup")},
			want: []config.Problem{{Path: "user", Message: "requires password"}},
		},
		{
			name: "password without user",
			c:    mongoconn.Config{Password: "env:P"},
			want: []config.Problem{{Path: "password", Message: "requires user"}},
		},
		{
			name: "relative tls ca",
			c:    mongoconn.Config{TLS: ptr(true), TLSCA: ptr("ca.pem")},
			want: []config.Problem{{Path: "tls_ca", Message: "must be an absolute path"}},
		},
		{
			name: "empty tls ca",
			c:    mongoconn.Config{TLS: ptr(true), TLSCA: ptr("")},
			want: []config.Problem{{Path: "tls_ca", Message: "must be an absolute path"}},
		},
		{
			name: "tls ca without tls",
			c:    mongoconn.Config{TLSCA: ptr("/etc/ssl/ca.pem")},
			want: []config.Problem{{Path: "tls_ca", Message: "requires tls: true"}},
		},
		{
			name: "tls ca with tls false",
			c:    mongoconn.Config{TLS: ptr(false), TLSCA: ptr("/etc/ssl/ca.pem")},
			want: []config.Problem{{Path: "tls_ca", Message: "requires tls: true"}},
		},
		{
			name: "uri with hosts",
			c:    mongoconn.Config{URI: "env:MONGO_URI", Hosts: []string{"db1:1"}},
			want: []config.Problem{{Path: "hosts", Message: "is not allowed with uri"}},
		},
		{
			name: "uri with replica_set",
			c:    mongoconn.Config{URI: "env:MONGO_URI", ReplicaSet: ptr("rs0")},
			want: []config.Problem{{Path: "replica_set", Message: "is not allowed with uri"}},
		},
		{
			name: "uri with user",
			c:    mongoconn.Config{URI: "env:MONGO_URI", User: ptr("backup")},
			want: []config.Problem{{Path: "user", Message: "is not allowed with uri"}},
		},
		{
			name: "uri with password",
			c:    mongoconn.Config{URI: "env:MONGO_URI", Password: "env:P"},
			want: []config.Problem{{Path: "password", Message: "is not allowed with uri"}},
		},
		{
			name: "uri with auth_db",
			c:    mongoconn.Config{URI: "env:MONGO_URI", AuthDB: ptr("admin")},
			want: []config.Problem{{Path: "auth_db", Message: "is not allowed with uri"}},
		},
		{
			name: "uri with tls",
			c:    mongoconn.Config{URI: "env:MONGO_URI", TLS: ptr(false)},
			want: []config.Problem{{Path: "tls", Message: "is not allowed with uri"}},
		},
		{
			name: "uri with tls_ca",
			c:    mongoconn.Config{URI: "env:MONGO_URI", TLSCA: ptr("/etc/ssl/ca.pem")},
			want: []config.Problem{{Path: "tls_ca", Message: "is not allowed with uri"}},
		},
		{
			name: "uri with read_preference",
			c:    mongoconn.Config{URI: "env:MONGO_URI", ReadPreference: ptr("nearest")},
			want: []config.Problem{{Path: "read_preference", Message: "is not allowed with uri"}},
		},
		{
			name: "uri with through is allowed",
			c:    mongoconn.Config{URI: "env:MONGO_URI", Through: ptr("tunnel")},
		},
		{
			name: "uri with wrong through",
			c:    mongoconn.Config{URI: "env:MONGO_URI", Through: ptr("proxy")},
			want: []config.Problem{{Path: "through", Message: "must be one of tunnel, direct"}},
		},
		{
			name: "uri with invalid fields in schema order",
			c: mongoconn.Config{URI: "env:MONGO_URI", Hosts: []string{}, ReplicaSet: ptr(""),
				Through: ptr("proxy"), User: ptr(""), Password: "env:P", AuthDB: ptr(""),
				TLS: ptr(true), TLSCA: ptr(""), ReadPreference: ptr("any")},
			want: []config.Problem{
				{Path: "hosts", Message: "is not allowed with uri"},
				{Path: "replica_set", Message: "is not allowed with uri"},
				{Path: "through", Message: "must be one of tunnel, direct"},
				{Path: "user", Message: "is not allowed with uri"},
				{Path: "password", Message: "is not allowed with uri"},
				{Path: "auth_db", Message: "is not allowed with uri"},
				{Path: "tls", Message: "is not allowed with uri"},
				{Path: "tls_ca", Message: "is not allowed with uri"},
				{Path: "read_preference", Message: "is not allowed with uri"},
			},
		},
		{
			name: "uri http scheme",
			c:    mongoconn.Config{URI: "http://h:1/"},
			want: []config.Problem{
				{Path: "uri", Message: "must start with mongodb:// or mongodb+srv://"},
			},
		},
		{
			name: "uri plain prefix",
			c:    mongoconn.Config{URI: "plain:mongodb://h:1/"},
		},
		{
			name: "uri user without password",
			c:    mongoconn.Config{URI: "mongodb://user@h:1/"},
			want: []config.Problem{{Path: "uri", Message: "has a user without password"}},
		},
		{
			name: "uri user without password scram",
			c:    mongoconn.Config{URI: "mongodb://user@h:1/?authMechanism=SCRAM-SHA-256"},
			want: []config.Problem{{Path: "uri", Message: "has a user without password"}},
		},
		{
			name: "uri user without password plain",
			c:    mongoconn.Config{URI: "mongodb://user@h:1/?authMechanism=PLAIN"},
			want: []config.Problem{{Path: "uri", Message: "has a user without password"}},
		},
		{
			name: "uri x509 without password",
			c:    mongoconn.Config{URI: "mongodb://user@h:1/?authMechanism=MONGODB-X509"},
		},
		{
			name: "uri with encoded parameter name",
			c:    mongoconn.Config{URI: "mongodb://h:1/?%74ls=true"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri with hash after the key password",
			c:    mongoconn.Config{URI: "mongodb://h:1/?tlsCertificateKeyFilePassword=fake#tail"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri with hash after a parameter",
			c:    mongoconn.Config{URI: "mongodb://h:1/?tls=true#x"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri srv with hash",
			c:    mongoconn.Config{URI: "mongodb+srv://cluster.example.invalid/?tls=true#x"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri with question mark in user info",
			c:    mongoconn.Config{URI: "mongodb://fake-user:fake?pw@h:1/"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri with lower case mechanism",
			c:    mongoconn.Config{URI: "mongodb://h:1/?authMechanism=mongodb-aws"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri with GSSAPI",
			c: mongoconn.Config{URI: "mongodb://fake-user:" +
				"fake-pw@h:1/?authMechanism=GSSAPI"},
			want: []config.Problem{
				{Path: "uri", Message: "authMechanism GSSAPI is not supported"},
			},
		},
		{
			name: "uri with a parameter name with U+0130",
			c:    mongoconn.Config{URI: "mongodb://h:1/?authMechan\u0130smProperties=A:b"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri with a hyphen in a parameter name",
			c:    mongoconn.Config{URI: "mongodb://h:1/?tls-x=true"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri with an empty parameter name",
			c:    mongoconn.Config{URI: "mongodb://h:1/?=x"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri srv with GSSAPI through direct",
			c: mongoconn.Config{URI: "mongodb+srv://cluster.example.invalid/?authMechanism=GSSAPI",
				Through: ptr("direct")},
			want: []config.Problem{
				{Path: "uri", Message: "authMechanism GSSAPI is not supported"},
			},
		},
		{
			name: "uri srv with lower case parameter name GSSAPI",
			c: mongoconn.Config{URI: "mongodb+srv://cluster.example.invalid/?authmechanism=GSSAPI",
				Through: ptr("direct")},
			want: []config.Problem{
				{Path: "uri", Message: "authMechanism GSSAPI is not supported"},
			},
		},
		{
			name: "uri srv with lower case mechanism",
			c: mongoconn.Config{URI: "mongodb+srv://cluster.example.invalid/" +
				"?authMechanism=mongodb-aws", Through: ptr("direct")},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "plus sign in port",
			c:    mongoconn.Config{Hosts: []string{"db:+1"}},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
			},
		},
		{
			name: "uri with port out of range",
			c:    mongoconn.Config{URI: "mongodb://h:99999/"},
			want: []config.Problem{
				{Path: "uri", Message: "is not a valid MongoDB connection string"},
			},
		},
		{
			name: "uri srv without host",
			c:    mongoconn.Config{URI: "mongodb+srv:///"},
			want: []config.Problem{{Path: "uri", Message: "must have a host"}},
		},
		{
			name: "uri srv",
			c:    mongoconn.Config{URI: "mongodb+srv://cluster.example.invalid/"},
		},
		{
			name: "uri srv through tunnel",
			c: mongoconn.Config{URI: "mongodb+srv://cluster.example.invalid/",
				Through: ptr("tunnel")},
			want: []config.Problem{
				{Path: "uri", Message: "mongodb+srv is not supported through tunnel"},
			},
		},
		{
			name: "uri srv through direct",
			c: mongoconn.Config{URI: "mongodb+srv://cluster.example.invalid/",
				Through: ptr("direct")},
		},
		{
			name: "uri reference is not read",
			c:    mongoconn.Config{URI: "env:MONGO_URI"},
		},
		{
			name: "uri file reference is not read",
			c:    mongoconn.Config{URI: "file:/etc/mongo-uri"},
		},
		{
			name: "all fields invalid in schema order",
			c: mongoconn.Config{
				Hosts:          []string{"db1"},
				ReplicaSet:     ptr(""),
				Through:        ptr("proxy"),
				User:           ptr(""),
				AuthDB:         ptr(""),
				TLSCA:          ptr("ca.pem"),
				ReadPreference: ptr("any"),
			},
			want: []config.Problem{
				{Path: "hosts[0]", Message: "must be host:port with a port from 1 to 65535"},
				{Path: "replica_set", Message: "must not be empty"},
				{Path: "through", Message: "must be one of tunnel, direct"},
				{Path: "user", Message: "must not be empty"},
				{Path: "auth_db", Message: "must not be empty"},
				{Path: "tls_ca", Message: "must be an absolute path"},
				{Path: "read_preference",
					Message: "must be one of primary, primaryPreferred, secondary, secondaryPreferred," +
						" nearest"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfig_TargetWarnings(t *testing.T) {
	tests := []struct {
		name   string
		c      mongoconn.Config
		target *config.TargetSettings
		want   []config.Problem
	}{
		{
			name:   "tunnel with local",
			c:      mongoconn.Config{Through: ptr("tunnel")},
			target: &config.TargetSettings{Transport: "local"},
			want: []config.Problem{{Path: "through",
				Message: "tunnel works as direct with transport local"}},
		},
		{
			name:   "tunnel with ssh",
			c:      mongoconn.Config{Through: ptr("tunnel")},
			target: &config.TargetSettings{Transport: "ssh"},
		},
		{
			name:   "direct with local",
			c:      mongoconn.Config{Through: ptr("direct")},
			target: &config.TargetSettings{Transport: "local"},
		},
		{
			name:   "no through with local",
			c:      mongoconn.Config{},
			target: &config.TargetSettings{Transport: "local"},
		},
		{
			name:   "tunnel with unknown transport",
			c:      mongoconn.Config{Through: ptr("tunnel")},
			target: &config.TargetSettings{Transport: "other"},
		},
		{
			name: "tunnel without target",
			c:    mongoconn.Config{Through: ptr("tunnel")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.TargetWarnings(tt.target); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.TargetWarnings() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfig_load(t *testing.T) {
	tests := []struct {
		name         string
		text         string
		wantProblems []string
		wantWarnings []string
		wantShown    []string
		notShown     []string
	}{
		{
			name: "tunnel with local transport",
			text: loadHead + "  - name: db\n    transport: local\n    sources:\n" +
				"      - type: " + testType + "\n        id: one\n        through: tunnel\n",
			wantWarnings: []string{"targets[0].sources[0].through: " +
				"tunnel works as direct with transport local"},
			wantShown: []string{"through: tunnel"},
		},
		{
			name: "ssh without through",
			text: loadHead + "  - name: web\n    transport: ssh\n" +
				"    host: web.example.invalid\n    user: backup\n" +
				"    known_hosts: /etc/mega-doub/known_hosts\n    auth: [agent]\n" +
				"    sources:\n      - type: " + testType + "\n        id: one\n",
			notShown: []string{"through"},
		},
		{
			name: "uri with secrets is hidden",
			text: loadHead + "  - name: db\n    transport: local\n    sources:\n" +
				"      - type: " + testType + "\n        id: one\n" +
				"        uri: plain:mongodb://fake-user:" +
				"fake-uri-password@h:1/" +
				"?tlsCertificateKeyFilePassword=fake-key-password\n",
			wantShown: []string{"uri: plain:***"},
			notShown:  []string{"fake-user", "fake-uri-password", "fake-key-password"},
		},
		{
			name: "uri literal without scheme",
			text: loadHead + "  - name: db\n    transport: local\n    sources:\n" +
				"      - type: " + testType + "\n        id: one\n" +
				"        uri: fake-uri-password\n",
			wantProblems: []string{"targets[0].sources[0].uri: " +
				"must start with mongodb:// or mongodb+srv://"},
			notShown: []string{"fake-uri-password"},
		},
		{
			name: "user with password reference",
			text: loadHead + "  - name: db\n    transport: local\n    sources:\n" +
				"      - type: " + testType + "\n        id: one\n        user: backup\n" +
				"        password: env:MONGO_PASSWORD\n",
			wantShown: []string{"password: env:MONGO_PASSWORD", "127.0.0.1:27017",
				"auth_db: admin", "tls: false", "read_preference: secondary"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loaded := loadConfig(t, tt.text)
			result := config.Validate(loaded)
			got := sourceEntries(result.Problems)
			if !slices.Equal(got, tt.wantProblems) {
				t.Errorf("source problems = %q, want %q", got, tt.wantProblems)
			}
			got = sourceEntries(result.Warnings)
			if !slices.Equal(got, tt.wantWarnings) {
				t.Errorf("source warnings = %q, want %q", got, tt.wantWarnings)
			}
			out, err := config.Show(loaded.Config)
			if err != nil {
				t.Fatalf("config.Show() error = %v", err)
			}
			for _, s := range tt.wantShown {
				if !strings.Contains(string(out), s) {
					t.Errorf("config show %q has no %q", out, s)
				}
			}
			for _, s := range tt.notShown {
				if strings.Contains(string(out), s) {
					t.Errorf("config show %q has %q", out, s)
				}
			}
		})
	}
}
