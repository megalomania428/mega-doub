// cspell:ignore azureblob azurefiles koofr linkbox netstorage nosuch oracleobjectstorage
// cspell:ignore chunker protondrive sftp webdav

package rclone

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// remote returns the source with the backend typ, its options and its secrets.
func remote(typ string, options map[string]string, secrets map[string]secret.Ref) Config {
	return Config{SourceBase: base,
		Remote: Remote{Type: typ, Options: options, Secrets: secrets}}
}

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name string
		c    Config
		want []config.Problem
	}{
		{
			name: "valid source",
			c: Config{SourceBase: base, Remote: Remote{Type: "s3",
				Options: map[string]string{"provider": "AWS", "region": "eu-central-1"},
				Secrets: map[string]secret.Ref{"access_key_id": "vault:depot/s3-id",
					"secret_access_key": "vault:depot/s3-secret"}},
				Path: "/bucket/prefix", FilterSyntax: ptr("rclone"),
				Filters: []string{"+ /releases/**", "- *"}, DeleteRemoved: ptr(true),
				Flags: map[string]string{"fast_list": "true", "transfers": "8"}},
		},
		{
			name: "missing backend",
			c:    remote("", map[string]string{"x": "y"}, nil),
			want: []config.Problem{{Path: "remote.type", Message: msgRequired}},
		},
		{
			name: "unknown backend leaves the options",
			c:    remote("nosuch", map[string]string{"x": "y"}, nil),
			want: []config.Problem{{Path: "remote.type", Message: msgUnknown}},
		},
		{
			name: "backend by prefix only",
			c:    remote("gcs", nil, nil),
			want: []config.Problem{{Path: "remote.type", Message: msgUnknown}},
		},
		{
			name: "unknown options",
			c: remote("s3", map[string]string{"no_such": "1", "a.b": "2"},
				map[string]secret.Ref{"global.dump": "env:DUMP"}),
			want: []config.Problem{
				{Path: `remote.options["a.b"]`, Message: msgNoOption},
				{Path: "remote.options.no_such", Message: msgNoOption},
				{Path: `remote.secrets["global.dump"]`, Message: msgNoOption},
			},
		},
		{
			name: "secret options in options",
			c: remote("sftp", map[string]string{"host": "h", "pass": "p", "port": "22"},
				nil),
			want: []config.Problem{
				{Path: "remote.options.host", Message: msgSecret},
				{Path: "remote.options.pass", Message: msgSecret},
			},
		},
		{
			name: "secret option of one provider",
			c:    remote("koofr", map[string]string{"password": "p"}, nil),
			want: []config.Problem{{Path: "remote.options.password", Message: msgSecret}},
		},
		{
			name: "headers in options",
			c:    remote("webdav", map[string]string{"headers": "Authorization,Bearer x"}, nil),
			want: []config.Problem{{Path: "remote.options.headers", Message: msgSecret}},
		},
		{
			name: "unmarked secret options in options",
			c: Config{SourceBase: base, Remote: Remote{Type: "s3",
				Options: map[string]string{"ibm_api_key": "k", "region": "eu"}}},
			want: []config.Problem{{Path: "remote.options.ibm_api_key", Message: msgSecret}},
		},
		{
			name: "codes and tokens of other backends",
			c: remote("mega", map[string]string{"2fa": "123456"},
				map[string]secret.Ref{"pass": "env:PASS"}),
			want: []config.Problem{{Path: "remote.options.2fa", Message: msgSecret}},
		},
		{
			name: "unmarked secret options in secrets",
			c:    remote("shade", nil, map[string]secret.Ref{"token": "env:TOKEN"}),
		},
		{
			name: "addresses with passwords",
			c: remote("sftp", map[string]string{"host": "h",
				"socks_proxy": "user:pass@proxy:1080", "http_proxy": "http://proxy:3128"},
				nil),
			want: []config.Problem{
				{Path: "remote.options.host", Message: msgSecret},
				{Path: "remote.options.socks_proxy", Message: msgSecret},
			},
		},
		{
			name: "password of socks_proxy with a slash",
			c: remote("ftp", map[string]string{"socks_proxy": "alice:pa/ss@proxy:1080"},
				nil),
			want: []config.Problem{{Path: "remote.options.socks_proxy", Message: msgSecret}},
		},
		{
			name: "address of http with a password",
			c:    remote("http", map[string]string{"url": "https://u:p@example.com/a"}, nil),
			want: []config.Problem{{Path: "remote.options.url", Message: msgSecret}},
		},
		{
			name: "addresses without passwords",
			c: remote("webdav", map[string]string{
				"url": "https://user@example.com/dav/a-b@c"}, nil),
		},
		{
			name: "headers of http in secrets",
			c:    remote("http", nil, map[string]secret.Ref{"headers": "env:HEADERS"}),
		},
		{
			name: "any option in secrets",
			c: remote("sftp", nil, map[string]secret.Ref{"host": "env:HOST",
				"port": "env:PORT", "pass": "env:PASS"}),
		},
		{
			name: "one name in both maps",
			c: remote("s3", map[string]string{"region": "eu-central-1"},
				map[string]secret.Ref{"region": "env:REGION"}),
			want: []config.Problem{
				{Path: "remote.options.region", Message: msgBoth},
				{Path: "remote.secrets.region", Message: msgBoth},
			},
		},
		{
			name: "one name in options and a null reference in secrets",
			c: remote("s3", map[string]string{"region": "eu-central-1"},
				map[string]secret.Ref{"region": ""}),
		},
		{
			name: "forbidden option of local",
			c:    remote("local", map[string]string{"links": "true", "copy_links": "true"}, nil),
			want: []config.Problem{{Path: "remote.options.links", Message: msgForbidden}},
		},
		{
			name: "NUL in an option",
			c:    remote("s3", map[string]string{"region": "eu\x00central"}, nil),
			want: []config.Problem{{Path: "remote.options.region", Message: msgNUL}},
		},
		{
			name: "forbidden options of sftp",
			c: remote("sftp", map[string]string{"ssh": "ssh -i key"},
				map[string]secret.Ref{"ask_password": "env:ASK"}),
			want: []config.Problem{
				{Path: "remote.options.ssh", Message: msgForbidden},
				{Path: "remote.secrets.ask_password", Message: msgForbidden},
			},
		},
		{
			name: "forbidden option of webdav",
			c: remote("webdav", nil,
				map[string]secret.Ref{"bearer_token_command": "env:CMD"}),
			want: []config.Problem{
				{Path: "remote.secrets.bearer_token_command", Message: msgForbidden}},
		},
		{
			name: "forbidden option of ftp",
			c:    remote("ftp", map[string]string{"ask_password": "true"}, nil),
			want: []config.Problem{
				{Path: "remote.options.ask_password", Message: msgForbidden}},
		},
		{
			name: "no_check_certificate of ftp in options",
			c:    remote("ftp", map[string]string{"no_check_certificate": "true"}, nil),
			want: []config.Problem{
				{Path: "remote.options.no_check_certificate", Message: msgForbidden}},
		},
		{
			name: "no_check_certificate of ftp in secrets",
			c: remote("ftp", nil,
				map[string]secret.Ref{"no_check_certificate": "env:NCC"}),
			want: []config.Problem{
				{Path: "remote.secrets.no_check_certificate", Message: msgForbidden}},
		},
		{
			name: "forbidden option of azureblob",
			c:    remote("azureblob", map[string]string{"use_az": "true"}, nil),
			want: []config.Problem{{Path: "remote.options.use_az", Message: msgForbidden}},
		},
		{
			name: "forbidden option of azurefiles",
			c:    remote("azurefiles", nil, map[string]secret.Ref{"use_az": "env:AZ"}),
			want: []config.Problem{{Path: "remote.secrets.use_az", Message: msgForbidden}},
		},
		{
			name: "env_auth of azureblob in options",
			c:    remote("azureblob", map[string]string{"env_auth": "true"}, nil),
			want: []config.Problem{{Path: "remote.options.env_auth", Message: msgForbidden}},
		},
		{
			name: "env_auth of azureblob in secrets",
			c:    remote("azureblob", nil, map[string]secret.Ref{"env_auth": "env:EA"}),
			want: []config.Problem{{Path: "remote.secrets.env_auth", Message: msgForbidden}},
		},
		{
			name: "env_auth of azurefiles in options",
			c:    remote("azurefiles", map[string]string{"env_auth": "true"}, nil),
			want: []config.Problem{{Path: "remote.options.env_auth", Message: msgForbidden}},
		},
		{
			name: "env_auth of azurefiles in secrets",
			c:    remote("azurefiles", nil, map[string]secret.Ref{"env_auth": "env:EA"}),
			want: []config.Problem{{Path: "remote.secrets.env_auth", Message: msgForbidden}},
		},
		{
			name: "forbidden option of s3",
			c:    remote("s3", map[string]string{"sdk_log_mode": "Request"}, nil),
			want: []config.Problem{
				{Path: "remote.options.sdk_log_mode", Message: msgForbidden}},
		},
		{
			name: "forbidden option of mega",
			c:    remote("mega", map[string]string{"debug": "true"}, nil),
			want: []config.Problem{{Path: "remote.options.debug", Message: msgForbidden}},
		},
		{
			name: "netstorage without secret",
			c:    remote("netstorage", nil, nil),
			want: []config.Problem{{Path: "remote.secrets.secret", Message: msgRequired}},
		},
		{
			name: "netstorage with a null secret",
			c:    remote("netstorage", nil, map[string]secret.Ref{"secret": ""}),
			want: []config.Problem{{Path: "remote.secrets.secret", Message: msgRequired}},
		},
		{
			name: "netstorage with the secret in options",
			c:    remote("netstorage", map[string]string{"secret": "s"}, nil),
			want: []config.Problem{
				{Path: "remote.options.secret", Message: msgSecret},
				{Path: "remote.secrets.secret", Message: msgRequired},
			},
		},
		{
			name: "netstorage with the secret in options and a null one in secrets",
			c: remote("netstorage", map[string]string{"secret": "s"},
				map[string]secret.Ref{"secret": ""}),
			want: []config.Problem{
				{Path: "remote.options.secret", Message: msgSecret},
				{Path: "remote.secrets.secret", Message: msgRequired},
			},
		},
		{
			name: "netstorage with secret",
			c:    remote("netstorage", nil, map[string]secret.Ref{"secret": "env:SECRET"}),
		},
		{
			name: "path",
			c: Config{SourceBase: base, Remote: Remote{Type: "memory"},
				Path: "a\nb"},
			want: []config.Problem{{Path: "path", Message: msgPath}},
		},
		{
			name: "carriage return in the path",
			c: Config{SourceBase: base, Remote: Remote{Type: "memory"},
				Path: "bucket\r"},
			want: []config.Problem{{Path: "path", Message: msgPath}},
		},
		{
			name: "NUL in the path",
			c: Config{SourceBase: base, Remote: Remote{Type: "memory"},
				Path: "a\x00b"},
			want: []config.Problem{{Path: "path", Message: msgPath}},
		},
		{
			name: "unknown filter syntax leaves the filters",
			c: Config{SourceBase: base, Remote: Remote{Type: "memory"},
				FilterSyntax: ptr("glob"), Filters: []string{"-"}},
			want: []config.Problem{{Path: "filter_syntax", Message: msgFilterSyntax}},
		},
		{
			name: "empty filter syntax",
			c: Config{SourceBase: base, Remote: Remote{Type: "memory"},
				FilterSyntax: ptr("")},
			want: []config.Problem{{Path: "filter_syntax", Message: msgFilterSyntax}},
		},
		{
			name: "problems of the rclone filters",
			c: Config{SourceBase: base, Remote: Remote{Type: "memory"},
				Filters: []string{"+ a", "-"}},
			want: []config.Problem{{Path: "filters[1]",
				Message: "the sign must be followed by exactly one space"}},
		},
		{
			name: "problems of the regexp filters",
			c: Config{SourceBase: base, Remote: Remote{Type: "memory"},
				FilterSyntax: ptr("regexp"), Filters: []string{"- ", "+ a"}},
			want: []config.Problem{{Path: "filters[0]",
				Message: "the pattern must not be empty"}},
		},
		{
			name: "order of the fields",
			c: Config{SourceBase: base, Remote: Remote{Type: "nosuch"}, Path: "a\nb",
				FilterSyntax: ptr("glob"), Flags: map[string]string{"dry_run": "true"}},
			want: []config.Problem{
				{Path: "remote.type", Message: msgUnknown},
				{Path: "path", Message: msgPath},
				{Path: "filter_syntax", Message: msgFilterSyntax},
				{Path: "flags.dry_run", Message: msgManaged},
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

func TestConfig_Validate_secretOptions(t *testing.T) {
	// The options that rclone does not mark secret, by backend.
	tests := []struct {
		backend, option string
	}{
		{"http", "headers"},
		{"webdav", "headers"},
		{"linkbox", "web_token"},
		{"mega", "2fa"},
		{"oracleobjectstorage", "sse_customer_key"},
		{"protondrive", "2fa"},
		{"s3", "ibm_api_key"},
		{"shade", "token"},
	}
	for _, tt := range tests {
		t.Run(tt.backend+"."+tt.option, func(t *testing.T) {
			c := remote(tt.backend, map[string]string{tt.option: "v"}, nil)
			want := config.Problem{Path: "remote.options." + tt.option, Message: msgSecret}
			if got := c.Validate(); !slices.Contains(got, want) {
				t.Errorf("Config.Validate() = %v, want %v in it", got, want)
			}
		})
	}
}

func TestConfig_Validate_wrappers(t *testing.T) {
	for _, typ := range []string{"alias", "archive", "cache", "chunker", "combine",
		"compress", "crypt", "hasher", "union"} {
		t.Run(typ, func(t *testing.T) {
			c := remote(typ, map[string]string{"remote": ":local:/srv"}, nil)
			want := []config.Problem{{Path: "remote.type",
				Message: fmt.Sprintf(msgUnsupported, typ)}}
			if got := c.Validate(); !reflect.DeepEqual(got, want) {
				t.Errorf("Config.Validate() = %v, want %v", got, want)
			}
		})
	}
}

func TestConfig_Validate_addressOptions(t *testing.T) {
	type addressCase struct {
		name, backend, option, value string
		want                         bool
	}
	// socks_proxy is cut at the first @, as rclone takes it.
	tests := []addressCase{
		{"ftp.socks_proxy", "ftp", "socks_proxy", "user:pass@proxy:1080", true},
		{"sftp.socks_proxy", "sftp", "socks_proxy", "user:pass@proxy:1080", true},
	}
	values := map[string]bool{
		"https://alice:pa/ss@example.com/":     true,
		"https://alice:p?s#x@example.com/":     true,
		"//user:pass@proxy:3128":               true,
		"http://user:pass@proxy:3128":          true,
		"HTTPS://user:pass@example.com/dav":    true,
		"https://alice@corp:pass@dav.example/": true,
		"//alice@corp:pass@proxy:3128":         true,
		"https://example.com/a@b":              false,
		"http://proxy:3128":                    false,
	}
	for _, o := range [][2]string{{"http", "url"}, {"webdav", "url"},
		{"ftp", "http_proxy"}, {"sftp", "http_proxy"}} {
		for _, v := range slices.Sorted(maps.Keys(values)) {
			tests = append(tests, addressCase{o[0] + "." + o[1] + " " + v, o[0], o[1], v,
				values[v]})
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := remote(tt.backend, map[string]string{tt.option: tt.value}, nil)
			problem := config.Problem{Path: "remote.options." + tt.option, Message: msgSecret}
			if got := c.Validate(); slices.Contains(got, problem) != tt.want {
				t.Errorf("Config.Validate() = %v, secret problem expected: %t", got, tt.want)
			}
		})
	}
}

func TestConfig_TargetWarnings(t *testing.T) {
	tests := []struct {
		name   string
		target config.TargetSettings
		want   []config.Problem
	}{
		{
			name:   "ssh",
			target: config.TargetSettings{Name: "web", Transport: "ssh"},
			want:   []config.Problem{{Message: msgSSH}},
		},
		{
			name:   "ssh with sudo",
			target: config.TargetSettings{Name: "web", Transport: "ssh", Sudo: true},
			want:   []config.Problem{{Message: msgSSH}},
		},
		{
			name:   "local with sudo",
			target: config.TargetSettings{Name: "db", Transport: "local", Sudo: true},
			want:   []config.Problem{{Message: msgSudo}},
		},
		{
			name:   "local without sudo",
			target: config.TargetSettings{Name: "db", Transport: "local"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Config{SourceBase: base, Remote: Remote{Type: "memory"}}
			if got := c.TargetWarnings(&tt.target); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.TargetWarnings() = %v, want %v", got, tt.want)
			}
		})
	}
}
