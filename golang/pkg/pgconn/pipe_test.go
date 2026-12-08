// cspell:ignore dbname hostaddr passfile PGPASS pgconn psql sslmode

package pgconn

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

func TestPlace_PipeCommand(t *testing.T) {
	text := func(s string) *string { return &s }
	port := 5433
	type args struct {
		program string
		opts    []Option
	}
	tests := []struct {
		name    string
		cfg     Config
		args    args
		want    transport.Cmd
		wantErr error
	}{
		{name: "defaults", args: args{program: "psql"},
			want: transport.Cmd{Path: "psql", Args: []string{
				"host='/var/run/postgresql' hostaddr='' port='5432' " +
					"application_name='mega-doub'"}}},
		{name: "all fields and options",
			cfg: Config{BinDir: text("/usr/lib/postgresql/17/bin"), Host: text("db"),
				Port: &port, User: text(`o'k\x`), Password: "env:PGPASS",
				SSLMode: text("require"), RunAs: text("postgres")},
			args: args{program: "psql", opts: []Option{WithArgs("-X", "-q"),
				WithDatabase("postgres"), WithPassfile("/tmp/tmp.abc")}},
			want: transport.Cmd{Path: "/usr/lib/postgresql/17/bin/psql", User: "postgres",
				Args: []string{"-X", "-q", `host='db' hostaddr='' port='5433' ` +
					`user='o\'k\\x' sslmode='require' dbname='postgres' ` +
					`passfile='/tmp/tmp.abc' application_name='mega-doub'`}}},
		{name: "empty user is kept", cfg: Config{User: text("")},
			args: args{program: "psql"},
			want: transport.Cmd{Path: "psql", Args: []string{"host='/var/run/postgresql' " +
				"hostaddr='' port='5432' user='' application_name='mega-doub'"}}},
		{name: "address", args: args{program: "psql",
			opts: []Option{WithAddress("/run/other", 6000)}},
			want: transport.Cmd{Path: "psql", Args: []string{
				"host='/run/other' hostaddr='' port='6000' application_name='mega-doub'"}}},
		{name: "no program", args: args{program: ""}, wantErr: errNoProgram},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := tt.cfg.Open(context.Background(),
				WithTransport(transport.NewLocal()))
			if err != nil {
				t.Fatalf("Config.Open() error = %v", err)
			}
			defer func() { _ = p.Close() }()
			got, err := p.PipeCommand(context.Background(), tt.args.program,
				tt.args.opts...)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Place.PipeCommand() error = %v, want %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Place.PipeCommand() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestPlace_PipeCommand_tunnel(t *testing.T) {
	local := "local"
	cfg := Config{RunOn: &local}
	p, err := cfg.Open(context.Background(), WithTransport(transport.NewLocal()),
		WithLocalTransport(transport.NewLocal()))
	if err != nil {
		t.Fatalf("Config.Open() error = %v", err)
	}
	defer func() { _ = p.Close() }()
	got, err := p.PipeCommand(context.Background(), "psql",
		WithAddress("/run/ignored", 6000))
	if err != nil {
		t.Fatalf("Place.PipeCommand() error = %v", err)
	}
	want := transport.Cmd{Path: "psql", Args: []string{"host='" + p.tunnel.Dir() +
		"' hostaddr='' port='5432' application_name='mega-doub'"}}
	if p.tunnel.Dir() == "" || !reflect.DeepEqual(got, want) {
		t.Errorf("Place.PipeCommand() = %#v, want %#v", got, want)
	}
}
