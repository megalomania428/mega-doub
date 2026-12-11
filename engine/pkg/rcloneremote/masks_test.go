// cspell:ignore configstruct hdfs namenode rcloneremote webdav

package rcloneremote

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configstruct"

	"github.com/megalomania428/mega-doub/pkg/mask"
)

// Test_secretMasks_listText checks the text that rclone prints for a list: parsed from
// the value by the type of the option and printed in CSV, as webdav does for headers and
// sftp for its environment.
func Test_secretMasks_listText(t *testing.T) {
	tests := []struct {
		name  string
		typ   string
		opt   string
		value string
		// secrets are the texts that the printed list must not have.
		secrets []string
	}{
		{name: "quotes", typ: "webdav", opt: "headers",
			value:   `"Cookie","sid=""fake-abc-1"""`,
			secrets: []string{`sid="fake-abc-1"`, `fake-abc-1`}},
		{name: "commas and spaces", typ: "webdav", opt: "headers",
			value:   `Cookie,"fake a, b",X-Fake,"  fake-c  "`,
			secrets: []string{"fake a, b", "  fake-c  "}},
		{name: "plain", typ: "webdav", opt: "headers",
			value: "Cookie,fake-abc-1", secrets: []string{"fake-abc-1"}},
		{name: "list option", typ: "hdfs", opt: "namenode",
			value:   `fake-host-1:8020,"fake ""host"" 2"`,
			secrets: []string{"fake-host-1:8020", `fake "host" 2`}},
		{name: "space separated", typ: "sftp", opt: "set_env",
			value:   `FAKE_A=fake-1 "FAKE_B=fake ""b"" 2" FAKE_C=fake-3`,
			secrets: []string{"fake-1", `fake "b" 2`, "fake-3"}},
		{name: "space separated, one item", typ: "sftp", opt: "ssh",
			value: `fake-ssh`, secrets: []string{"fake-ssh"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := fs.Find(tt.typ)
			if err != nil {
				t.Fatal(err)
			}
			list, err := configstruct.StringToInterface(info.Options.Get(tt.opt).Default,
				tt.value)
			if err != nil {
				t.Fatal(err)
			}
			got := mask.Apply(fmt.Sprint(list), secretMasks(info, tt.opt, tt.value))
			for _, secret := range tt.secrets {
				if strings.Contains(got, secret) {
					t.Errorf("printed list %q has %q", got, secret)
				}
			}
		})
	}
}

func Test_secretMasks(t *testing.T) {
	type args struct {
		typ   string
		name  string
		value string
	}
	tests := []struct {
		name string
		args args
		want []string
		// notWant are the texts that must not be masks.
		notWant []string
		// hidden are the passwords that the value and its text as an address parsed and
		// printed by url.URL must not have after the masks are applied.
		hidden []string
	}{
		{name: "empty", args: args{typ: "sftp", name: "pass"}},
		{name: "plain", args: args{typ: "sftp", name: "pass", value: "fake-pass-1"},
			want: []string{"fake-pass-1"}},
		{
			name: "headers",
			args: args{typ: "webdav", name: "headers",
				value: `"Cookie","fake-cookie=1",Authorization,fake-auth-2`},
			want: []string{`"Cookie","fake-cookie=1",Authorization,fake-auth-2`,
				"fake-cookie=1", "fake-auth-2"},
			notWant: []string{"Cookie", "Authorization"},
		},
		{
			name: "headers with quotes",
			args: args{typ: "webdav", name: "headers",
				value: `Cookie,"sid=""fake-abc-1"""`},
			want: []string{`Cookie,"sid=""fake-abc-1"""`, `sid="fake-abc-1"`,
				`"sid=""fake-abc-1"""`},
		},
		{
			name: "space separated list",
			args: args{typ: "sftp", name: "set_env",
				value: `FAKE_A=fake-1 "FAKE_B=fake ""b"" 2"`},
			want: []string{`FAKE_A=fake-1 "FAKE_B=fake ""b"" 2"`, "FAKE_A=fake-1",
				`FAKE_B=fake "b" 2`, `"FAKE_B=fake ""b"" 2"`},
		},
		{
			name: "list",
			args: args{typ: "hdfs", name: "namenode",
				value: "fake-host-1:8020,fake-host-2:8020"},
			want: []string{"fake-host-1:8020,fake-host-2:8020", "fake-host-1:8020",
				"fake-host-2:8020"},
		},
		{
			name: "address with a password",
			args: args{typ: "webdav", name: "url",
				value: "https://fake-user:fake%40pass@example.invalid/dav"},
			want: []string{"https://fake-user:fake%40pass@example.invalid/dav",
				"fake@pass", "fake%40pass"},
			notWant: []string{"//fake-user:fake%40pass"},
			hidden:  []string{"fake@pass", "fake%40pass"},
		},
		{
			name: "address with a lowercase percent-encoded password",
			args: args{typ: "webdav", name: "url",
				value: "https://fake-user:ab%2fcd@example.invalid/dav"},
			want:   []string{"ab%2fcd", "ab%2Fcd", "ab/cd"},
			hidden: []string{"ab%2fcd", "ab%2Fcd", "ab/cd"},
		},
		{
			name: "address with @ in the password",
			args: args{typ: "webdav", name: "url", value: "https://u:p@ss@h/"},
			want: []string{"p%40ss", "p@ss"}, hidden: []string{"p%40ss", "p@ss"},
		},
		{
			name: "address with @ after the authority",
			args: args{typ: "webdav", name: "url",
				value: "https://fake-user:fake-pass-1@example.invalid/a@b:c"},
			want:    []string{"fake-pass-1"},
			notWant: []string{"c", "b:c"},
		},
		{
			name: "proxy with a password",
			args: args{typ: "sftp", name: "socks_proxy",
				value: "fake-user:fake-pass-1@127.0.0.1:1080"},
			want: []string{"fake-user:fake-pass-1@127.0.0.1:1080", "fake-pass-1"},
		},
		{
			name: "proxy with :// in the password",
			args: args{typ: "sftp", name: "socks_proxy",
				value: "fake-user:fake-pa://ss@127.0.0.1:1080"},
			want: []string{"fake-user:fake-pa://ss@127.0.0.1:1080", "fake-pa://ss"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := fs.Find(tt.args.typ)
			if err != nil {
				t.Fatal(err)
			}
			got := secretMasks(info, tt.args.name, tt.args.value)
			checkMasks(t, got, tt.want...)
			for _, m := range tt.notWant {
				if slices.Contains(got, m) {
					t.Errorf("secretMasks() = %q has %q", got, m)
				}
			}
			if tt.want == nil && got != nil {
				t.Errorf("secretMasks() = %q, want none", got)
			}
			texts := []string{tt.args.value}
			if u, err := url.Parse(tt.args.value); err == nil {
				texts = append(texts, u.String())
			}
			for _, text := range texts {
				masked := mask.Apply(text, got)
				for _, password := range tt.hidden {
					if strings.Contains(masked, password) {
						t.Errorf("masked %q has %q", masked, password)
					}
				}
			}
		})
	}
}

func Test_tokenMasks(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  []string
	}{
		{name: "not JSON", value: "fake-plain"},
		{name: "JSON without tokens", value: `{"token_type":"Bearer"}`},
		{name: "empty tokens", value: `{"access_token":"","refresh_token":""}`},
		{
			name:  "both",
			value: `{"access_token":"fake-a","refresh_token":"fake-r"}`,
			want:  []string{"fake-a", "fake-r"},
		},
		{
			name:  "access only",
			value: `{"access_token":"fake a/b=="}`,
			want:  []string{"fake a/b==", "fake+a%2Fb%3D%3D"},
		},
		{name: "wrong type", value: `{"access_token":1}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tokenMasks(tt.value)
			checkMasks(t, got, tt.want...)
			if tt.want == nil && got != nil {
				t.Errorf("tokenMasks() = %q, want none", got)
			}
		})
	}
}
