// cspell:ignore connstring dbsrv fsynclock mongoconn mongofsync

package mongofsync

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"
	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// sourceType is the source type of the tests that carries the freeze hook.
const sourceType = "mongofsync-test"

// hookedSource is the source type sourceType: the common fields only.
type hookedSource struct {
	config.SourceBase `yaml:",inline"`
}

func (hookedSource) Validate() []config.Problem {
	return nil
}

func init() {
	Register()
	config.Register(sourceType, func(node *yaml.Node,
		opts ...yaml.Option) (config.SourceConfig, error) {
		var s hookedSource
		return s, node.Load(&s, opts...)
	})
}

// valueOf returns a pointer to v.
func valueOf[T any](v T) *T {
	return &v
}

// baseConfig returns the configuration with the provider only.
func baseConfig() Config {
	return Config{FreezerBase: config.FreezerBase{Provider: Provider}}
}

func TestRegister(t *testing.T) {
	Register()
	Register()
	if _, ok := config.FreezerDecoderFor(Provider); !ok {
		t.Fatalf("config.FreezerDecoderFor(%q) ok = false", Provider)
	}
	got, err := hook.BuildFreezer(Provider, hook.WithFreezerConfig(baseConfig()),
		hook.WithFreezerTransport(transport.NewLocal()))
	if err != nil {
		t.Fatalf("hook.BuildFreezer() error = %v", err)
	}
	if got.Name() != Provider {
		t.Errorf("hook.BuildFreezer().Name() = %q, want %q", got.Name(), Provider)
	}
	if _, ok := got.(hook.Recoverer); !ok {
		t.Errorf("hook.BuildFreezer() = %T, want a hook.Recoverer", got)
	}
}

func Test_decode(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		want    config.FreezerConfig
		wantErr bool
	}{
		{name: "fields of one server",
			text: "provider: mongo-fsynclock\nhosts: ['db1:27017']\nthrough: tunnel\n" +
				"user: backup\npassword: env:MONGO_PASSWORD\n",
			want: Config{FreezerBase: config.FreezerBase{Provider: Provider},
				Config: mongoconn.Config{Hosts: []string{"db1:27017"},
					Through: valueOf(mongoconn.ThroughTunnel), User: valueOf("backup"),
					Password: "env:MONGO_PASSWORD"}}},
		{name: "provider only", text: "provider: mongo-fsynclock\n", want: baseConfig()},
		{name: "unknown key", text: "provider: mongo-fsynclock\nlock_timeout: 1m\n",
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Load([]byte(tt.text), &doc); err != nil {
				t.Fatal(err)
			}
			got, err := decode(doc.Content[0], yaml.WithKnownFields())
			if (err != nil) != tt.wantErr {
				t.Fatalf("decode() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("decode() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Validate(t *testing.T) {
	withFields := func(c mongoconn.Config) Config {
		return Config{FreezerBase: config.FreezerBase{Provider: Provider}, Config: c}
	}
	uriProblem := []config.Problem{{Path: "uri", Message: msgURI}}
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "defaults", c: baseConfig()},
		{name: "one host", c: withFields(mongoconn.Config{Hosts: []string{"db1:27017"}})},
		{name: "two hosts",
			c:    withFields(mongoconn.Config{Hosts: []string{"db1:27017", "db2:27017"}}),
			want: []config.Problem{{Path: "hosts", Message: msgHosts}}},
		{name: "replica set", c: withFields(mongoconn.Config{ReplicaSet: valueOf("rs0")}),
			want: []config.Problem{{Path: "replica_set", Message: msgReplicaSet}}},
		{name: "read preference",
			c: withFields(mongoconn.Config{ReadPreference: valueOf("primary")}),
			want: []config.Problem{{Path: "read_preference",
				Message: msgReadPreference}}},
		{name: "problem of mongoconn",
			c: withFields(mongoconn.Config{Hosts: []string{"db1"}}),
			want: []config.Problem{{Path: "hosts[0]",
				Message: "must be host:port with a port from 1 to 65535"}}},
		{name: "uri of one server",
			c: withFields(mongoconn.Config{URI: "mongodb://db1:27017/?tls=true"})},
		{name: "uri with directConnection",
			c: withFields(mongoconn.Config{
				URI: "mongodb://db1:27017/?directConnection=true"})},
		{name: "uri with replicaSet", want: uriProblem,
			c: withFields(mongoconn.Config{URI: "mongodb://db1:27017/?replicaSet=rs0"})},
		{name: "uri with two hosts", want: uriProblem,
			c: withFields(mongoconn.Config{URI: "mongodb://db1:27017,db2:27017/"})},
		{name: "uri with loadBalanced", want: uriProblem,
			c: withFields(mongoconn.Config{
				URI: "mongodb://db1:27017/?loadBalanced=true"})},
		{name: "uri with directConnection=false", want: uriProblem,
			c: withFields(mongoconn.Config{
				URI: "mongodb://db1:27017/?directConnection=false"})},
		{name: "uri mongodb+srv", want: uriProblem,
			c: withFields(mongoconn.Config{
				URI: "plain:mongodb+srv://cluster.example.com/"})},
		{name: "uri reference", c: withFields(mongoconn.Config{URI: "env:MONGO_URI"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.c.Validate()
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func Test_connProblem(t *testing.T) {
	tests := []struct {
		name string
		cs   connstring.ConnString
		want string
	}{
		{name: "one host", cs: connstring.ConnString{Scheme: connstring.SchemeMongoDB,
			Hosts: []string{"db1:27017"}}},
		{name: "one host with directConnection",
			cs: connstring.ConnString{Scheme: connstring.SchemeMongoDB,
				Hosts: []string{"db1:27017"}, DirectConnection: true,
				DirectConnectionSet: true}},
		{name: "srv", want: msgURI, cs: connstring.ConnString{
			Scheme: connstring.SchemeMongoDBSRV, Hosts: []string{"db1:27017"}}},
		{name: "two hosts", want: msgURI, cs: connstring.ConnString{
			Scheme: connstring.SchemeMongoDB, Hosts: []string{"db1:27017", "db2:27017"}}},
		{name: "replica set", want: msgURI, cs: connstring.ConnString{
			Scheme: connstring.SchemeMongoDB, Hosts: []string{"db1:27017"},
			ReplicaSet: "rs0"}},
		{name: "load balanced", want: msgURI, cs: connstring.ConnString{
			Scheme: connstring.SchemeMongoDB, Hosts: []string{"db1:27017"},
			LoadBalanced: true}},
		{name: "directConnection=false", want: msgURI, cs: connstring.ConnString{
			Scheme: connstring.SchemeMongoDB, Hosts: []string{"db1:27017"},
			DirectConnectionSet: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := connProblem(&tt.cs); got != tt.want {
				t.Errorf("connProblem() = %q, want %q", got, tt.want)
			}
		})
	}
}

// otherConfig is a configuration of another provider.
type otherConfig struct {
	config.FreezerBase
}

// Validate implements config.FreezerConfig.
func (otherConfig) Validate() []config.Problem {
	return nil
}

func Test_build(t *testing.T) {
	local := transport.NewLocal()
	withPassword := baseConfig()
	withPassword.User, withPassword.Password = valueOf("backup"), "env:MONGO_PASSWORD"
	withURI := baseConfig()
	withURI.URI = "env:MONGO_URI"
	resolver := secret.New(secret.VaultOptions{})
	tests := []struct {
		name    string
		opts    []hook.FreezerOption
		wantErr string
	}{
		{name: "fields without secrets", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(baseConfig()), hook.WithFreezerTransport(local)}},
		{name: "password with resolver", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(withPassword), hook.WithFreezerTransport(local),
			hook.WithFreezerResolver(resolver)}},
		{name: "other configuration", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(otherConfig{}), hook.WithFreezerTransport(local)},
			wantErr: "unexpected configuration type"},
		{name: "no transport", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(baseConfig())},
			wantErr: "the transport of the target is required"},
		{name: "password without resolver", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(withPassword), hook.WithFreezerTransport(local)},
			wantErr: "the resolver of secrets is required"},
		{name: "uri without resolver", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(withURI), hook.WithFreezerTransport(local)},
			wantErr: "the resolver of secrets is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := build(tt.opts...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("build() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("build() error = %v", err)
			}
			f, ok := got.(*freezer)
			if !ok || !f.unknown {
				t.Errorf("build() = %#v, want a freezer that does not know the server",
					got)
			}
		})
	}
}

// storageHead is a configuration up to the list of targets.
const storageHead = "---\nstorage:\n  url: /srv/storage\n  snapshot_id: main\n" +
	"  password: env:PASSWORD\ntargets:\n  - name: db\n    transport: local\n" +
	"    sources:\n      - type: " + sourceType + "\n        id: one\n" +
	"        hooks:\n          freeze:\n            provider: mongo-fsynclock\n"

// checked is what the validation and config show make of a configuration: the
// problems and the warnings of the sources and the text of config show.
type checked struct {
	problems, warnings []string
	shown              string
}

// check loads text from a file, validates it and shows it.
func check(t *testing.T, text string) checked {
	t.Helper()
	file := filepath.Join(t.TempDir(), "freeze.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(file)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	result := config.Validate(loaded)
	out, err := config.Show(loaded.Config)
	if err != nil {
		t.Fatalf("config.Show() error = %v", err)
	}
	return checked{problems: ofSources(result.Problems),
		warnings: ofSources(result.Warnings), shown: string(out)}
}

// ofSources returns "path: message" of the problems of the sources, sorted.
func ofSources(found []config.Problem) []string {
	var lines []string
	for _, p := range found {
		if strings.HasPrefix(p.Path, "targets[0].sources[") {
			lines = append(lines, p.Path+": "+p.Message)
		}
	}
	slices.Sort(lines)
	return lines
}

func TestConfig_load(t *testing.T) {
	const at = "targets[0].sources[0].hooks.freeze."
	const fields = "            "
	tests := []struct {
		name         string
		text         string
		wantProblems []string
		wantWarnings []string
		wantShown    []string
		notShown     []string
	}{
		{name: "defaults", text: storageHead,
			wantShown: []string{"provider: mongo-fsynclock", "127.0.0.1:27017",
				"auth_db: admin", "tls: false"},
			notShown: []string{"read_preference", "through"}},
		{name: "replica set and two hosts",
			text: storageHead + fields + "hosts: ['db1:27017', 'db2:27017']\n" +
				fields + "replica_set: rs0\n",
			wantProblems: []string{at + "hosts: " + msgHosts,
				at + "replica_set: " + msgReplicaSet}},
		{name: "read preference",
			text:         storageHead + fields + "read_preference: primary\n",
			wantProblems: []string{at + "read_preference: " + msgReadPreference}},
		{name: "uri with replicaSet",
			text: storageHead + fields +
				"uri: mongodb://db1:27017/?replicaSet=rs0\n",
			wantProblems: []string{at + "uri: " + msgURI}},
		{name: "tunnel with local transport",
			text: storageHead + fields + "through: tunnel\n",
			wantWarnings: []string{at +
				"through: tunnel works as direct with transport local"},
			wantShown: []string{"through: tunnel"}},
		{name: "password reference",
			text: storageHead + fields + "user: backup\n" + fields +
				"password: env:MONGO_PASSWORD\n",
			wantShown: []string{"user: backup", "password: env:MONGO_PASSWORD"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := check(t, tt.text)
			if !slices.Equal(got.problems, tt.wantProblems) {
				t.Errorf("problems = %q, want %q", got.problems, tt.wantProblems)
			}
			if !slices.Equal(got.warnings, tt.wantWarnings) {
				t.Errorf("warnings = %q, want %q", got.warnings, tt.wantWarnings)
			}
			for _, s := range tt.wantShown {
				if !strings.Contains(got.shown, s) {
					t.Errorf("config show %q has no %q", got.shown, s)
				}
			}
			for _, s := range tt.notShown {
				if strings.Contains(got.shown, s) {
					t.Errorf("config show %q has %q", got.shown, s)
				}
			}
		})
	}
}
