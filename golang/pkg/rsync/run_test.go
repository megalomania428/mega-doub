// cspell:ignore rsync ASKPASS

package rsync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

func TestRun_options(t *testing.T) {
	// The fields are paths below the temporary directory of the test.
	type args struct {
		target  config.TargetSettings
		path    string
		partial string
		state   string
		dst     string
		// prefix and passVar are the prefix of the key directory and the passphrase
		// variable.
		prefix  string
		passVar string
		// resolver passes the secret resolver.
		resolver bool
	}
	local := config.TargetSettings{Name: "t", Transport: "local"}
	key := config.TargetSettings{Name: "t", Transport: "ssh", Host: "h",
		Auth: []string{"key"}, Key: "plain:k"}
	withPass := key
	withPass.KeyPassphrase = "plain:p"
	def := func(a args) args {
		if a.path == "" {
			a.path = "src"
		}
		if a.partial == "" {
			a.partial = "state/rsync-partial/t/s"
		}
		if a.state == "" {
			a.state = "state"
		}
		if a.dst == "" {
			a.dst = "copy"
		}
		return a
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{name: "target without the transport", args: args{},
			wantErr: `the transport of the target "" must be local or ssh`},
		{name: "relative path of the source", args: args{target: local, path: "."},
			wantErr: `the path "." must be absolute`},
		{name: "source path inside the relative state directory", args: args{
			target: local, state: "REL"}, wantErr: "is the state directory"},
		{name: "partial is the copy", args: args{target: local, partial: "copy"},
			wantErr: "is not inside"},
		{name: "partial inside the copy", args: args{target: local, partial: "copy/p"},
			wantErr: "is not inside"},
		{name: "partial holds the copy", args: args{target: local,
			partial: "state/rsync-partial/p", dst: "state/rsync-partial/p/copy"},
			wantErr: "overlaps the copy of the source"},
		{name: "partial inside the copy inside the state directory", args: args{
			target: local, partial: "state/rsync-partial/c/p",
			dst: "state/rsync-partial/c"}, wantErr: "overlaps the copy of the source"},
		{name: "partial holds the state directory", args: args{target: local,
			partial: "p", state: "p/state"}, wantErr: "is not inside"},
		{name: "partial is the state directory", args: args{target: local,
			partial: "state"}, wantErr: "is not inside"},
		{name: "partial is the directory of the partial files", args: args{target: local,
			partial: "state/rsync-partial"}, wantErr: "is not inside"},
		{name: "partial elsewhere in the state directory", args: args{target: local,
			partial: "state/database"}, wantErr: "is not inside"},
		{name: "partial inside a local source path outside the state directory",
			args:    args{target: local, path: "src", partial: "src/important"},
			wantErr: "is not inside"},
		{name: "key without the prefix of the key directory", args: args{target: key,
			resolver: true}, wantErr: `the prefix of the key directory "" must be`},
		{name: "prefix of the key directory with a separator", args: args{target: key,
			resolver: true, prefix: "a/b-"},
			wantErr: `the prefix of the key directory "a/b-" must be`},
		{name: "key without the resolver", args: args{target: key, prefix: "files-"},
			wantErr: "the secret resolver is required for the key"},
		{name: "prefix of the key directory with an asterisk", args: args{target: key,
			resolver: true, prefix: "a*-"},
			wantErr: `the prefix of the key directory "a*-" must be`},
		{name: "prefix of the key directory with NUL", args: args{target: key,
			resolver: true, prefix: "a\x00-"},
			wantErr: `the prefix of the key directory "a\x00-" must be`},
		{name: "passphrase variable of OpenSSH", args: args{target: withPass,
			resolver: true, prefix: "files-", passVar: "SSH_ASKPASS"},
			wantErr: `the passphrase variable "SSH_ASKPASS" is not a variable name`},
		{name: "passphrase variable without the prefix", args: args{target: withPass,
			resolver: true, prefix: "files-", passVar: "PATH"},
			wantErr: `the passphrase variable "PATH" is not a variable name`},
		{name: "passphrase variable of the prefix that is not a name", args: args{
			target: withPass, resolver: true, prefix: "files-", passVar: "MEGA_DOUB_A-B"},
			wantErr: `the passphrase variable "MEGA_DOUB_A-B" is not a variable name`},
		{name: "passphrase variable that is not a name", args: args{target: withPass,
			resolver: true, prefix: "files-", passVar: "1A"},
			wantErr: `the passphrase variable "1A" is not a variable name`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			a := def(tt.args)
			in := func(p string) string { return filepath.Join(base, p) }
			var resolver secret.Resolver
			if a.resolver {
				resolver = secret.New(secret.VaultOptions{})
			}
			path, state := in(a.path), in(a.state)
			// created are the paths that Run must not create.
			created := []string{in(a.partial), in(a.state), in(a.dst)}
			switch {
			case a.path == ".":
				// The relative path goes as is.
				path = a.path
			case a.state == "REL":
				// The state directory is relative to the working directory, the path of
				// the source lies inside it.
				t.Chdir(base)
				path, state = in("state/data"), "state"
				created = []string{in(a.partial), in(a.dst), in("state"), in("state/data")}
			}
			_, err := Run(context.Background(), WithPaths(path),
				WithDestination(in(a.dst)), WithProgram(in("rsync")),
				WithRemoteProgram("rsync"), WithTarget(a.target), WithResolver(resolver),
				WithTransport(transport.NewLocal()), WithStateDir(state),
				WithPartialDir(in(a.partial)), WithKeyDirPrefix(a.prefix),
				WithPassphraseVar(a.passVar))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Run() error = %v, want %q", err, tt.wantErr)
			}
			if noResolver := tt.name == "key without the resolver"; noResolver &&
				!errors.Is(err, ErrNoResolver) {
				t.Errorf("Run() error = %v, want ErrNoResolver", err)
			}
			// Nothing is created: neither the partial directory nor the key directory.
			for _, p := range created {
				if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s exists after the error: %v", p, err)
				}
			}
		})
	}
}

func TestRun_workDirLink(t *testing.T) {
	tests := []struct {
		name string
		// link is the working directory, a link to target; both are below the
		// temporary directory.
		link, target string
		// state is the relative state directory, the path of the source lies inside
		// the real one.
		state, path string
	}{
		{name: "missing state directory below the link", link: "alias", target: "data",
			state: "state", path: "data/state/x"},
		{name: "parent of the link", link: "link", target: "data/sub",
			state: "../state", path: "data/state/x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(base, tt.target), 0o755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(base, tt.link)
			if err := os.Symlink(filepath.Join(base, tt.target), link); err != nil {
				t.Fatal(err)
			}
			t.Chdir(link)
			_, err = Run(context.Background(),
				WithPaths(filepath.Join(base, tt.path)),
				WithDestination(filepath.Join(base, "copy")),
				WithProgram(filepath.Join(base, "rsync")),
				WithTarget(config.TargetSettings{Name: "t", Transport: "local"}),
				WithTransport(transport.NewLocal()), WithStateDir(tt.state),
				WithPartialDir(tt.state+"/rsync-partial/t/s"))
			if err == nil || !strings.Contains(err.Error(), "is the state directory") {
				t.Fatalf("Run() error = %v, want the path inside the state directory", err)
			}
			if _, err := os.Lstat(filepath.Join(base, "data/state")); !errors.Is(err,
				os.ErrNotExist) {
				t.Errorf("the state directory exists after the error: %v", err)
			}
		})
	}
}

func Test_job_prepareKey(t *testing.T) {
	requirePrograms(t, "sh")
	type args struct {
		key        string
		passphrase string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "line feeds", args: args{key: "a\nb\n"}, want: "a\nb\n"},
		{name: "no final line feed", args: args{key: "a\nb"}, want: "a\nb\n"},
		{name: "crlf", args: args{key: "a\r\nb\r\n"}, want: "a\nb\n"},
		{name: "crlf without the final one", args: args{key: "a\r\nb"}, want: "a\nb\n"},
		{name: "mixed", args: args{key: "a\nb\r\nc\r\n\r\n"}, want: "a\nb\nc\n\n"},
		{name: "lone carriage return is kept", args: args{key: "a\rb\n"},
			want: "a\rb\n"},
		{name: "crlf with a passphrase", args: args{key: "a\r\nb\r\n", passphrase: "p"},
			want: "a\nb\n"},
		{name: "crlf with the last line feed cut", args: args{key: "a\r\nb\r"},
			want: "a\nb\n"},
		{name: "lf with a carriage return at the end", args: args{key: "a\nb\r"},
			want: "a\nb\n"},
		{name: "crlf with the last line feed cut and a passphrase",
			args: args{key: "a\r\nb\r", passphrase: "p"}, want: "a\nb\n"},
		{name: "lf with a carriage return at the end and a passphrase",
			args: args{key: "a\nb\r", passphrase: "p"}, want: "a\nb\n"},
		{name: "only the last carriage return goes", args: args{key: "a\rb\r"},
			want: "a\rb\n"},
		{name: "carriage return after the last crlf", args: args{key: "a\r\n\r"},
			want: "a\n"},
		{name: "carriage return only", args: args{key: "\r"}, want: "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			j := &job{
				o: options{paths: []string{"/etc"}, stateDir: state,
					resolver: secret.New(secret.VaultOptions{}), keyDirPrefix: "files-",
					passphraseVar: "MEGA_DOUB_FILES_KEY_PASSPHRASE",
					target: config.TargetSettings{Name: "t", Transport: "ssh",
						Auth: []string{"key"}, Key: secret.Ref("plain:" + tt.args.key)}},
				ssh: true,
			}
			if tt.args.passphrase != "" {
				j.o.target.KeyPassphrase = secret.Ref("plain:" + tt.args.passphrase)
			}
			if err := j.prepareKey(context.Background()); err != nil {
				t.Fatalf("job.prepareKey() error = %v", err)
			}
			defer j.cleanup()
			if got := readFile(t, j.keyFile); got != tt.want {
				t.Errorf("key file = %q, want %q", got, tt.want)
			}
		})
	}
}
