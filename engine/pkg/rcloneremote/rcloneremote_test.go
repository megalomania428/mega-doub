// cspell:ignore fichier Funknown internxt rcloneremote webdav

package rcloneremote

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/obscure"
)

func TestNew(t *testing.T) {
	type args struct {
		typ       string
		options   map[string]string
		secrets   map[string]string
		tokenFile string
	}
	tests := []struct {
		name string
		args args
		// wantPlain are the values of the section as they are, wantRevealed the ones
		// that obscure.Reveal turns into the value.
		wantPlain    map[string]string
		wantRevealed map[string]string
		wantErr      string
	}{
		{
			name:    "unknown backend",
			args:    args{typ: "fake-backend"},
			wantErr: `unknown rclone backend "fake-backend"`,
		},
		{
			name:    "type as an option",
			args:    args{typ: "memory", options: map[string]string{"type": "local"}},
			wantErr: `rclone option "type" is not allowed`,
		},
		{
			name: "global option as a secret",
			args: args{typ: "memory",
				secrets: map[string]string{"global.transfers": "fake-1"}},
			wantErr: `rclone option "global.transfers" is not allowed`,
		},
		{
			name: "option and secret",
			args: args{typ: "sftp", options: map[string]string{"pass": "fake-pass-1"},
				secrets: map[string]string{"pass": "fake-pass-1"}},
			wantErr: `rclone option "pass" is set both as an option and as a secret`,
		},
		{
			name: "invalid value",
			args: args{typ: "sftp", options: map[string]string{"port": "fake-port-1"},
				secrets: map[string]string{"key_file_pass": "fake-pass-1"}},
			wantErr: `invalid value of rclone option "port"`,
		},
		{
			name:    "invalid value of a secret",
			args:    args{typ: "sftp", secrets: map[string]string{"port": "fake-port-1"}},
			wantErr: `invalid value of rclone option "port"`,
		},
		{
			name:    "token without a file",
			args:    args{typ: "drive", secrets: map[string]string{"token": "fake-token-1"}},
			wantErr: "the file of the rclone token is required",
		},
		{
			name: "IsPassword is obscured",
			args: args{typ: "sftp", options: map[string]string{"host": "127.0.0.1"},
				secrets: map[string]string{"pass": "fake-pass-1", "user": "fake-user-1"}},
			wantPlain:    map[string]string{"host": "127.0.0.1", "user": "fake-user-1"},
			wantRevealed: map[string]string{"pass": "fake-pass-1"},
		},
		{
			name: "fichier passwords are not obscured",
			args: args{typ: "fichier", secrets: map[string]string{
				"api_key": "fake-key-1", "file_password": "fake-pass-1",
				"folder_password": "fake-pass-2"}},
			wantPlain: map[string]string{"api_key": "fake-key-1",
				"file_password": "fake-pass-1", "folder_password": "fake-pass-2"},
		},
		{
			name: "internxt mnemonic is obscured",
			args: args{typ: "internxt", secrets: map[string]string{
				"mnemonic": "fake-words-1", "pass": "fake-pass-1"}},
			wantRevealed: map[string]string{"mnemonic": "fake-words-1",
				"pass": "fake-pass-1"},
		},
		{
			name:    "required secret is missing",
			args:    args{typ: "netstorage"},
			wantErr: `rclone option "secret" is required`,
		},
		{
			name:    "required secret is empty",
			args:    args{typ: "netstorage", secrets: map[string]string{"secret": ""}},
			wantErr: `rclone option "secret" is required`,
		},
		{
			name: "required secret is set",
			args: args{typ: "netstorage",
				secrets: map[string]string{"secret": "fake-secret-1"}},
			wantRevealed: map[string]string{"secret": "fake-secret-1"},
		},
		{
			name:      "empty password stays empty",
			args:      args{typ: "sftp", secrets: map[string]string{"pass": ""}},
			wantPlain: map[string]string{"pass": ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := New(tt.args.typ, WithOptions(tt.args.options),
				WithSecrets(tt.args.secrets), WithTokenFile(tt.args.tokenFile))
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("New() error = %v, want %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			for key, want := range tt.wantPlain {
				if got := r.values[key]; got != want {
					t.Errorf("value %s = %q, want %q", key, got, want)
				}
			}
			for key, want := range tt.wantRevealed {
				got, err := obscure.Reveal(r.values[key])
				if err != nil || got != want {
					t.Errorf("Reveal(value %s) = %q, %v, want %q", key, got, err, want)
				}
				checkMasks(t, r.Masks(), want, r.values[key])
			}
		})
	}
}

func TestRemote_Open(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "fake-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	type args struct {
		typ     string
		options map[string]string
		secrets map[string]string
		path    string
	}
	tests := []struct {
		name    string
		args    args
		wantErr string
		// exact tells that the text of the error is wantErr as a whole.
		exact bool
		// absent are the values that the text of the error must not contain.
		absent []string
	}{
		{name: "local", args: args{typ: "local", path: dir}},
		{name: "local missing path", args: args{typ: "local",
			path: filepath.Join(dir, "fake-missing")}},
		{name: "memory", args: args{typ: "memory", path: memoryRoot(t)}},
		{
			name:    "path is a file",
			args:    args{typ: "local", path: file},
			wantErr: "path is not a directory",
			exact:   true,
		},
		{
			name: "sftp without a server",
			args: args{typ: "sftp",
				options: map[string]string{"host": "127.0.0.1", "port": closedPort(t)},
				secrets: map[string]string{"user": "fake-user-1", "pass": "fake-pass-1"}},
			wantErr: "connection refused",
			absent:  []string{"fake-user-1", "fake-pass-1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := New(tt.args.typ, WithOptions(tt.args.options),
				WithSecrets(tt.args.secrets))
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			s := openSession(t)
			f, err := r.Open(s.Context(), s.Name(), tt.args.path)
			if tt.wantErr == "" && (err != nil || f == nil || f.Name() != s.Name()) {
				t.Fatalf("Open() = %v, %v, want an Fs of the section %s", f, err, s.Name())
			}
			if tt.wantErr != "" {
				if err == nil || (tt.exact && err.Error() != tt.wantErr) ||
					!strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Open() error = %v, want %s", err, tt.wantErr)
				}
				if f != nil {
					t.Errorf("Open() Fs = %v with an error, want nil", f)
				}
				for _, value := range append(tt.absent, r.Masks()...) {
					if strings.Contains(err.Error(), value) {
						t.Errorf("Open() error %q has a value", err)
					}
				}
			}
			if got, _ := config.FileGetValue(s.Name(), "type"); got != tt.args.typ {
				t.Errorf("type of the section = %q, want %q", got, tt.args.typ)
			}
			if pass, ok := tt.args.secrets["pass"]; ok {
				got, _ := config.FileGetValue(s.Name(), "pass")
				if revealed, err := obscure.Reveal(got); err != nil || revealed != pass {
					t.Errorf("pass of the section is not the obscured value")
				}
			}
			if err := r.Close(context.Background()); err != nil {
				t.Errorf("Close() error = %v", err)
			}
			if hasSection(s.Name()) {
				t.Errorf("section %s is there after Close", s.Name())
			}
			if err := r.Close(context.Background()); err != nil {
				t.Errorf("repeated Close() error = %v", err)
			}
		})
	}
}

func TestRemote_Open_errorFs(t *testing.T) {
	r, err := New(failingBackend, WithSecrets(map[string]string{"pass": "fake-pass-1"}))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	s := openSession(t)
	before := failingShutdowns.Load()
	f, err := r.Open(s.Context(), s.Name(), "fake-path")
	if err == nil || f != nil || strings.Contains(err.Error(), "fake-pass-1") ||
		!strings.Contains(err.Error(), "failed") {
		t.Fatalf("Open() = %v, %v, want a masked error", f, err)
	}
	if got := failingShutdowns.Load(); got != before {
		t.Errorf("Shutdown calls before Close = %d, want %d", got, before)
	}
	if err := r.Close(context.Background()); err != nil {
		t.Errorf("Close() error = %v", err)
	}
	if got := failingShutdowns.Load(); got != before+1 {
		t.Errorf("Shutdown calls after Close = %d, want %d", got, before+1)
	}
}

func TestRemote_Open_twice(t *testing.T) {
	r, err := New("memory")
	if err != nil {
		t.Fatal(err)
	}
	s := openSession(t)
	if _, err := r.Open(s.Context(), s.Name(), memoryRoot(t)); err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if _, err := r.Open(s.Context(), s.Name(), memoryRoot(t)); err == nil {
		t.Errorf("repeated Open() error = nil")
	}
	if err := r.Close(context.Background()); err != nil {
		t.Errorf("Close() error = %v", err)
	}
}

func TestRemote_MaskError_quoted(t *testing.T) {
	tests := []struct {
		name string
		typ  string
		// option holds the secret, parts are the texts that the error of rclone prints
		// with %q.
		option string
		secret string
		parts  []string
	}{
		{name: "address", typ: "webdav", option: "url", secret: "https://u:pa\"ss@h/\n",
			parts: []string{"https://u:pa\"ss@h/\n", `pa"ss`}},
		{name: "quote and backslash", typ: "sftp", option: "pass",
			secret: `fake"pass\1`, parts: []string{`fake"pass\1`}},
		{name: "control and non-ASCII", typ: "sftp", option: "pass",
			secret: "fake\x07\u2028é-1", parts: []string{"fake\x07\u2028é-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := New(tt.typ, WithSecrets(map[string]string{tt.option: tt.secret}))
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			for _, part := range tt.parts {
				got := r.MaskError(fmt.Errorf("bad %q here", part)).Error()
				quoted := strconv.Quote(part)
				for _, value := range []string{part, quoted[1 : len(quoted)-1]} {
					if strings.Contains(got, value) {
						t.Errorf("MaskError() = %q has %q", got, value)
					}
				}
			}
		})
	}
}

func TestRemote_MaskError(t *testing.T) {
	r, err := New("sftp", WithSecrets(map[string]string{"pass": "fake-pass-1"}))
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.Join(context.Canceled, errors.New("bad fake-pass-1"))
	got := r.MaskError(cause)
	if strings.Contains(got.Error(), "fake-pass-1") {
		t.Errorf("MaskError() = %q has the secret", got)
	}
	if !errors.Is(got, context.Canceled) {
		t.Errorf("MaskError() does not match context.Canceled")
	}
	if inner := errors.Unwrap(got); inner == nil ||
		strings.Contains(inner.Error(), "fake-pass-1") {
		t.Errorf("Unwrap() = %v, want the masked copy", inner)
	}
	if r.MaskError(nil) != nil {
		t.Errorf("MaskError(nil) != nil")
	}
}

// A token in the address of an error is masked: the fields of the token of the secret and
// of the file, and any value of the parameters, also a refreshed token that is not among
// the masks.
func TestRemote_MaskError_addressToken(t *testing.T) {
	const (
		secretAccess  = "fake-secret-access"
		secretRefresh = "fake-secret-refresh"
		fileAccess    = "fake-file-access"
		fileRefresh   = "fake-file-refresh"
		unknown       = "fake-unknown-access"
	)
	secret := `{"access_token":"` + secretAccess + `","refresh_token":"` +
		secretRefresh + `","token_type":"Bearer"}`
	saved := `{"access_token":"` + fileAccess + `","refresh_token":"` + fileRefresh +
		`","token_type":"Bearer"}`
	path := filepath.Join(t.TempDir(), "token.json")
	writeTokenFile(t, path, secret, saved)
	withFile, err := New("memory", WithSecrets(map[string]string{"token": secret}),
		WithTokenFile(path))
	if err != nil {
		t.Fatal(err)
	}
	withoutFile, err := New("memory", WithSecrets(map[string]string{"token": secret}),
		WithTokenFile(filepath.Join(t.TempDir(), "none.json")))
	if err != nil {
		t.Fatal(err)
	}
	address := func(param, value string) string {
		return "Get \"https://cloud.mail.ru/api/v2/x?" + param + "=" + value +
			"&email=a%40b.invalid\": dial tcp: lookup failed"
	}
	tests := []struct {
		name   string
		remote *Remote
		text   string
		hidden []string
	}{
		{name: "access token of the secret", remote: withoutFile,
			text: address("access_token", secretAccess), hidden: []string{secretAccess}},
		{name: "refresh token of the secret", remote: withoutFile,
			text:   address("refresh_token", secretRefresh),
			hidden: []string{secretRefresh}},
		{name: "access token of the file", remote: withFile,
			text: address("access_token", fileAccess), hidden: []string{fileAccess}},
		{name: "refresh token of the file", remote: withFile,
			text: address("refresh_token", fileRefresh), hidden: []string{fileRefresh}},
		{name: "access token of the secret beside the file", remote: withFile,
			text: address("access_token", secretAccess), hidden: []string{secretAccess}},
		{name: "unknown access token", remote: withFile,
			text: address("access_token", unknown), hidden: []string{unknown}},
		{name: "unknown token", remote: withoutFile,
			text: address("token", unknown), hidden: []string{unknown}},
		{name: "unknown refresh token at the end", remote: withoutFile,
			text: "refresh failed: ?refresh_token=" + unknown, hidden: []string{unknown}},
		{name: "unknown before a space", remote: withoutFile,
			text: "url ?access_token=" + unknown + " failed", hidden: []string{unknown}},
		{name: "unknown with percent encoding", remote: withoutFile,
			text:   address("access_token", "fake%2Funknown%3D"),
			hidden: []string{"fake%2Funknown"}},
		{name: "access token of the file in plain text", remote: withFile,
			text: "bad " + fileAccess, hidden: []string{fileAccess}},
		{name: "refresh token of the file in plain text", remote: withFile,
			text: "bad " + fileRefresh, hidden: []string{fileRefresh}},
		{name: "unknown token with the mask token",
			remote: &Remote{masks: []string{"token"}},
			text:   address("access_token", unknown), hidden: []string{unknown}},
		{name: "unknown token with the mask access",
			remote: &Remote{masks: []string{"access"}},
			text:   address("access_token", unknown), hidden: []string{unknown}},
		{name: "plain secret in the text", remote: withoutFile,
			text: "bad " + secretAccess, hidden: []string{secretAccess}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.remote.MaskError(errors.New(tt.text))
			for _, value := range tt.hidden {
				if strings.Contains(got.Error(), value) {
					t.Errorf("MaskError() = %q has %q", got, value)
				}
				if inner := errors.Unwrap(got); inner != nil &&
					strings.Contains(inner.Error(), value) {
					t.Errorf("Unwrap() = %q has %q", inner, value)
				}
			}
		})
	}
	got := withFile.MaskError(errors.New(address("access_token", unknown))).Error()
	if !strings.Contains(got, "access_token=***&email=a%40b.invalid") {
		t.Errorf("MaskError() = %q, want the name and the rest of the address", got)
	}
}
