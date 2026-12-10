// cspell:ignore abab abcd abcde xabcdex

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
