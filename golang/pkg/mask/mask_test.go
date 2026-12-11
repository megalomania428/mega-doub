// cspell:ignore abab abcd abcde mytoken xabcdex

package mask

import "testing"

func TestApply(t *testing.T) {
	type args struct {
		s     string
		masks []string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "no masks", args: args{s: "fake-a"}, want: "fake-a"},
		{name: "no match", args: args{s: "fake-a", masks: []string{"fake-b"}}, want: "fake-a"},
		{name: "one", args: args{s: "x fake-a y", masks: []string{"fake-a"}}, want: "x *** y"},
		{
			name: "every occurrence",
			args: args{s: "fake-a fake-a", masks: []string{"fake-a"}},
			want: "*** ***",
		},
		{
			name: "several",
			args: args{s: "fake-a:fake-b", masks: []string{"fake-a", "fake-b"}},
			want: "***:***",
		},
		{name: "empty", args: args{s: "fake-a", masks: []string{""}}, want: "fake-a"},
		{
			name: "empty among others",
			args: args{s: "fake-a", masks: []string{"", "fake-a"}},
			want: "***",
		},
		{
			name: "repeated",
			args: args{s: "fake-a", masks: []string{"fake-a", "fake-a"}},
			want: "***",
		},
		{
			name: "overlapping",
			args: args{s: "abcde", masks: []string{"abcd", "cde"}},
			want: "***",
		},
		{
			name: "overlapping in reverse order",
			args: args{s: "abcde", masks: []string{"cde", "abcd"}},
			want: "***",
		},
		{
			name: "inside another",
			args: args{s: "xabcdex", masks: []string{"bcd", "abcde"}},
			want: "x***x",
		},
		{
			name: "overlapping occurrences",
			args: args{s: "aaa", masks: []string{"aa"}},
			want: "***",
		},
		{
			name: "adjacent occurrences",
			args: args{s: "abab", masks: []string{"ab"}},
			want: "******",
		},
		{
			name: "stars",
			args: args{s: "fake-a *", masks: []string{"fake-a", "*"}},
			want: "*** ***",
		},
		{
			name: "unicode",
			args: args{s: "ключ fake-ё", masks: []string{"fake-ё"}},
			want: "ключ ***",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Apply(tt.args.s, tt.args.masks); got != tt.want {
				t.Errorf("Apply() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyParams(t *testing.T) {
	tests := []struct {
		name string
		s    string
		want string
	}{
		{name: "none", s: "no secrets here", want: "no secrets here"},
		{
			name: "access token before &",
			s:    "GET https://x.invalid/a?access_token=fake-a&b=1",
			want: "GET https://x.invalid/a?access_token=***&b=1",
		},
		{
			name: "refresh token",
			s:    "https://x.invalid/a?b=1&refresh_token=fake-r&c=2",
			want: "https://x.invalid/a?b=1&refresh_token=***&c=2",
		},
		{name: "token at the end", s: "url?token=fake-t", want: "url?token=***"},
		{
			name: "before a space",
			s:    "url?token=fake-t failed",
			want: "url?token=*** failed",
		},
		{
			name: "before a double quote",
			s:    `Get "https://x.invalid/?token=fake-t": dial`,
			want: `Get "https://x.invalid/?token=***": dial`,
		},
		{
			name: "before a single quote",
			s:    "'https://x.invalid/?token=fake-t' failed",
			want: "'https://x.invalid/?token=***' failed",
		},
		{
			name: "encoded value",
			s:    "?access_token=fake%2Fa%3D%3D&x=1",
			want: "?access_token=***&x=1",
		},
		{
			name: "several",
			s:    "?access_token=fake-a&refresh_token=fake-r&token=fake-t",
			want: "?access_token=***&refresh_token=***&token=***",
		},
		{
			name: "address in the middle",
			s:    "error: Post https://x.invalid/t?access_token=fake-a EOF",
			want: "error: Post https://x.invalid/t?access_token=*** EOF",
		},
		{name: "empty value", s: "?token=&x=1", want: "?token=&x=1"},
		{name: "other name", s: "?mytoken=fake-m", want: "?mytoken=fake-m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ApplyParams(tt.s); got != tt.want {
				t.Errorf("ApplyParams() = %q, want %q", got, tt.want)
			}
		})
	}
}
