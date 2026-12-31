// cspell:ignore ftwrl mysqlconn mysqld mysqlftwrl

package mysqlftwrl

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// ptr returns a pointer to v.
func ptr[T any](v T) *T {
	return &v
}

// driverConfig returns a valid configuration with the client driver.
func driverConfig() Config {
	return Config{FreezerBase: config.FreezerBase{Provider: Provider},
		Config: mysqlconn.Config{Client: ptr(mysqlconn.ClientDriver)}}
}

// loadNode returns the node of the mapping of text.
func loadNode(t *testing.T, text string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Load([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Content[0]
}

func TestRegister(t *testing.T) {
	for range 2 {
		Register()
	}
	_, ok := config.FreezerDecoderFor(Provider)
	if !ok {
		t.Fatalf("config.FreezerDecoderFor(%q) is not registered", Provider)
	}
	f, err := hook.BuildFreezer(Provider, hook.WithFreezerDir(t.TempDir()),
		hook.WithFreezerConfig(driverConfig()), hook.WithFreezerTransport(transport.NewLocal()))
	switch {
	case err != nil:
		t.Fatalf("hook.BuildFreezer() error = %v", err)
	case f.Name() != Provider:
		t.Errorf("hook.BuildFreezer().Name() = %q, want %q", f.Name(), Provider)
	}
	if _, isRecoverer := f.(hook.Recoverer); isRecoverer {
		t.Error("hook.BuildFreezer() is a hook.Recoverer, want none: the lock ends with " +
			"the session")
	}
}

func Test_decode(t *testing.T) {
	type args struct {
		text string
	}
	tests := []struct {
		name    string
		args    args
		want    config.FreezerConfig
		wantErr bool
	}{
		{
			name: "all fields",
			args: args{text: "provider: mysql-ftwrl\nhost: db.internal\nport: 3307\n" +
				"user: backup\npassword: env:MYSQL_PASSWORD\nrun_on: local\n" +
				"client: driver\nflavor: mariadb\nlock_wait_timeout: 15s\n"},
			want: Config{FreezerBase: config.FreezerBase{Provider: Provider},
				Config: mysqlconn.Config{Host: ptr("db.internal"), Port: ptr(3307),
					User: ptr("backup"), Password: "env:MYSQL_PASSWORD",
					RunOn: ptr(mysqlconn.RunOnLocal), Client: ptr(mysqlconn.ClientDriver)},
				Flavor:          ptr(mysqlconn.FamilyMariaDB),
				LockWaitTimeout: ptr(config.Duration(15 * time.Second))},
		},
		{
			name: "only provider",
			args: args{text: "provider: mysql-ftwrl\n"},
			want: Config{FreezerBase: config.FreezerBase{Provider: Provider}},
		},
		{
			name:    "unknown key",
			args:    args{text: "provider: mysql-ftwrl\nlabel: x\n"},
			wantErr: true,
		},
		{
			name:    "duration without a unit",
			args:    args{text: "provider: mysql-ftwrl\nlock_wait_timeout: 60\n"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decode(loadNode(t, tt.args.text), yaml.WithKnownFields())
			if (err != nil) != tt.wantErr {
				t.Fatalf("decode() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("decode() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Validate(t *testing.T) {
	requiredProblem := config.Problem{Path: "flavor", Message: msgFlavorRequired}
	flavorProblem := config.Problem{Path: "flavor", Message: msgFlavor}
	waitProblem := config.Problem{Path: "lock_wait_timeout", Message: msgLockWait}
	// withWait is the configuration with the client driver and lock_wait_timeout d.
	withWait := func(d time.Duration) Config {
		c := driverConfig()
		c.LockWaitTimeout = ptr(config.Duration(d))
		return c
	}
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{name: "driver", c: driverConfig()},
		{name: "driver with flavor", c: Config{Flavor: ptr(mysqlconn.FamilyMySQL),
			Config: mysqlconn.Config{Client: ptr(mysqlconn.ClientDriver)}}},
		{name: "client mysql by default without flavor",
			want: []config.Problem{requiredProblem},
			c:    Config{FreezerBase: config.FreezerBase{Provider: Provider}}},
		{name: "client mysql without flavor", want: []config.Problem{requiredProblem},
			c: Config{Config: mysqlconn.Config{Client: ptr(mysqlconn.ClientMysql)}}},
		{name: "client mysql with flavor mariadb",
			c: Config{Flavor: ptr(mysqlconn.FamilyMariaDB)}},
		{name: "unknown flavor", want: []config.Problem{flavorProblem},
			c: Config{Flavor: ptr(mysqlconn.Family("percona"))}},
		{name: "unknown flavor with driver", want: []config.Problem{flavorProblem},
			c: Config{Flavor: ptr(mysqlconn.Family("MySQL")),
				Config: mysqlconn.Config{Client: ptr(mysqlconn.ClientDriver)}}},
		{name: "unknown client is reported by mysqlconn only",
			c: Config{Config: mysqlconn.Config{Client: ptr("psql")}},
			want: []config.Problem{{Path: "client",
				Message: "must be one of mysql, driver"}}},
		{name: "1s", c: withWait(time.Second)},
		{name: "1h", c: withWait(time.Hour)},
		{name: "zero", c: withWait(0), want: []config.Problem{waitProblem}},
		{name: "negative", c: withWait(-time.Second), want: []config.Problem{waitProblem}},
		{name: "below 1s", c: withWait(500 * time.Millisecond),
			want: []config.Problem{waitProblem}},
		{name: "above 1h", c: withWait(time.Hour + time.Second),
			want: []config.Problem{waitProblem}},
		{name: "part of a second", c: withWait(1500 * time.Millisecond),
			want: []config.Problem{waitProblem}},
		{name: "problems of mysqlconn first",
			c: Config{Config: mysqlconn.Config{Port: ptr(0)},
				LockWaitTimeout: ptr(config.Duration(0))},
			want: []config.Problem{{Path: "port", Message: "must be from 1 to 65535"},
				requiredProblem, waitProblem}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Warnings(t *testing.T) {
	c := driverConfig()
	c.DefaultsFile = ptr("/root/.my.cnf")
	c.RunAs = ptr("mysql")
	var w config.Warner = c
	want := []config.Problem{
		{Path: "defaults_file", Message: "driver client does not read defaults_file"},
		{Path: "client", Message: "driver client cannot use run_as without password"},
	}
	if got := w.Warnings(); !reflect.DeepEqual(got, want) {
		t.Errorf("Config.Warnings() = %#v, want %#v", got, want)
	}
}

func TestConfig_HoldsControl(t *testing.T) {
	tests := []struct {
		name string
		c    mysqlconn.Config
		want bool
	}{
		{name: "default", want: true},
		{name: "mysql on the target", c: mysqlconn.Config{Client: ptr(mysqlconn.ClientMysql),
			RunOn: ptr(mysqlconn.RunOnTarget)}, want: true},
		{name: "mysql on the local host",
			c: mysqlconn.Config{RunOn: ptr(mysqlconn.RunOnLocal)}},
		{name: "driver", c: mysqlconn.Config{Client: ptr(mysqlconn.ClientDriver)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var h config.ControlHolder = Config{Config: tt.c}
			if got := h.HoldsControl(); got != tt.want {
				t.Errorf("Config.HoldsControl() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestConfig_MarshalYAML(t *testing.T) {
	set := driverConfig()
	set.User = ptr("backup")
	set.Flavor = ptr(mysqlconn.FamilyMySQL)
	set.LockWaitTimeout = ptr(config.Duration(90 * time.Second))
	tests := []struct {
		name string
		c    Config
		want string
	}{
		{name: "defaults", c: driverConfig(),
			want: "provider: mysql-ftwrl\nhost: /var/run/mysqld/mysqld.sock\n" +
				"port: 3306\nrun_on: target\nclient: driver\nlock_wait_timeout: 1m0s\n"},
		{name: "set values", c: set,
			want: "provider: mysql-ftwrl\nhost: /var/run/mysqld/mysqld.sock\n" +
				"port: 3306\nuser: backup\nrun_on: target\nclient: driver\n" +
				"flavor: mysql\nlock_wait_timeout: 1m30s\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := yaml.Dump(tt.c)
			if err != nil || string(out) != tt.want {
				t.Fatalf("yaml.Dump() = %q, %v, want %q", out, err, tt.want)
			}
			// The shown values load to the same provider with the same effective values.
			back, err := decode(loadNode(t, string(out)), yaml.WithKnownFields())
			if err != nil {
				t.Fatalf("decode() of the output error = %v", err)
			}
			if again, _ := yaml.Dump(back); string(again) != tt.want {
				t.Errorf("yaml.Dump() of the loaded output = %q, want %q", again, tt.want)
			}
		})
	}
}

// foreignConfig is a configuration of another provider.
type foreignConfig struct {
	config.FreezerBase
}

// Validate implements config.FreezerConfig.
func (foreignConfig) Validate() []config.Problem {
	return nil
}

func Test_build(t *testing.T) {
	withPassword := driverConfig()
	withPassword.Password = "env:MYSQL_PASSWORD"
	mysqlClient := driverConfig()
	mysqlClient.Client = ptr(mysqlconn.ClientMysql)
	withFlavor := mysqlClient
	withFlavor.Flavor = ptr(mysqlconn.FamilyMySQL)
	localRun := withFlavor
	localRun.RunOn = ptr(mysqlconn.RunOnLocal)
	otherClient := driverConfig()
	otherClient.Client = ptr("psql")
	local := transport.NewLocal()
	dir := t.TempDir()
	tests := []struct {
		name    string
		opts    []hook.FreezerOption
		wantErr string
	}{
		{name: "driver", opts: []hook.FreezerOption{hook.WithFreezerConfig(driverConfig()),
			hook.WithFreezerDir(dir), hook.WithFreezerTransport(local)}},
		{name: "password with resolver", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(withPassword), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local), hook.WithFreezerResolver(secret.New(
				secret.VaultOptions{}))}},
		{name: "configuration of another provider", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(foreignConfig{}), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local)},
			wantErr: "mysql-ftwrl: unexpected configuration type"},
		{name: "client mysql", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(withFlavor), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local)}},
		{name: "client mysql without flavor", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(mysqlClient), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local)},
			wantErr: "mysql-ftwrl: flavor is required with client mysql"},
		{name: "client mysql run_on local", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(localRun), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local), hook.WithFreezerLocalTransport(local)}},
		{name: "client mysql run_on local without local transport",
			opts: []hook.FreezerOption{hook.WithFreezerConfig(localRun),
				hook.WithFreezerDir(dir), hook.WithFreezerTransport(local)},
			wantErr: "mysql-ftwrl: the local transport is required for run_on: local"},
		{name: "unknown client", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(otherClient), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local)},
			wantErr: `mysql-ftwrl: client "psql" is not supported`},
		{name: "no directory", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(driverConfig()), hook.WithFreezerTransport(local)},
			wantErr: "mysql-ftwrl: the directory of the result is required"},
		{name: "no transport", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(driverConfig()), hook.WithFreezerDir(dir)},
			wantErr: "mysql-ftwrl: the transport of the target is required"},
		{name: "password without resolver", opts: []hook.FreezerOption{
			hook.WithFreezerConfig(withPassword), hook.WithFreezerDir(dir),
			hook.WithFreezerTransport(local)},
			wantErr: "mysql-ftwrl: the resolver of secrets is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := build(tt.opts...)
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("build() error = %v, want prefix %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("build() error = %v", err)
			}
			f, ok := got.(*freezer)
			if !ok || f.dir != dir || f.lockWait != time.Minute || f.open == nil {
				t.Errorf("build() = %#v, want a freezer of %q with 1m0s", got, dir)
			}
		})
	}
}
