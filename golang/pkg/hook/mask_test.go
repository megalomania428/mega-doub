// cspell:ignore xabcx abcab abcabc

package hook

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

func Test_maskText(t *testing.T) {
	type args struct {
		s     string
		masks []string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "no masks", args: args{s: "token abc"}, want: "token abc"},
		{name: "empty mask", args: args{s: "abc", masks: []string{""}}, want: "abc"},
		{name: "one", args: args{s: "token abc end", masks: []string{"abc"}},
			want: "token *** end"},
		{name: "overlap", args: args{s: "abcde", masks: []string{"abcd", "cde"}}, want: "***"},
		{name: "inside", args: args{s: "xabcx", masks: []string{"abc", "b"}}, want: "x***x"},
		{name: "adjacent", args: args{s: "abab", masks: []string{"ab"}}, want: "******"},
		{name: "repeated", args: args{s: "aaa", masks: []string{"aa"}}, want: "***"},
		{name: "stars", args: args{s: "a*b", masks: []string{"*", "***"}}, want: "a***b"},
		{name: "unicode", args: args{s: "ключ секрет", masks: []string{"секрет"}},
			want: "ключ ***"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maskText(tt.args.s, tt.args.masks); got != tt.want {
				t.Errorf("maskText() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_maskEnd(t *testing.T) {
	type args struct {
		s     string
		masks []string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "start of a value at the end", args: args{s: "line abc",
			masks: []string{"abcdef"}}, want: "line ***"},
		{name: "longest start", args: args{s: "line abcab",
			masks: []string{"ab", "abcabc"}}, want: "line ***"},
		{name: "whole values", args: args{s: "abc x abc", masks: []string{"abc"}},
			want: "*** x ***"},
		{name: "no start of a value", args: args{s: "line xyz",
			masks: []string{"abcdef", ""}}, want: "line xyz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maskEnd(tt.args.s, tt.args.masks); got != tt.want {
				t.Errorf("maskEnd() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_truncate(t *testing.T) {
	type args struct {
		s     string
		limit int
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "short", args: args{s: "abc", limit: 3}, want: "abc"},
		{name: "ascii", args: args{s: "abcd", limit: 3}, want: "abc"},
		{name: "rune boundary", args: args{s: "aжb", limit: 2}, want: "a"},
		{name: "after rune", args: args{s: "aжb", limit: 3}, want: "aж"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := truncate(tt.args.s, tt.args.limit); got != tt.want {
				t.Errorf("truncate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_maskError(t *testing.T) {
	type args struct {
		err   error
		masks []string
	}
	exit := &transport.ExitError{Path: "/bin/hook-abc", Args: []string{"x", "abc"},
		Code: 3, Stderr: "failed abc\n"}
	// A tail that the transport may have cut starts with the end of the value abcdef.
	pad := strings.Repeat("z", tailCut)
	cutTail := &transport.ExitError{Path: "/bin/hook", Args: []string{"run"}, Code: 1,
		Stderr: "def tail" + pad}
	tests := []struct {
		name     string
		args     args
		wantText string
		wantExit *transport.ExitError
		wantIs   error
	}{
		{name: "nil", args: args{masks: []string{"abc"}}},
		{name: "exit", args: args{err: exit, masks: []string{"abc"}},
			wantText: "/bin/hook-*** x ***: exit code 3: failed ***",
			wantExit: &transport.ExitError{Path: "/bin/hook-***", Args: []string{"x", "***"},
				Code: 3, Stderr: "failed ***\n"}},
		{name: "cut tail", args: args{err: cutTail, masks: []string{"abcdef", "xyz"}},
			wantText: "/bin/hook run: exit code 1: *** tail" + pad,
			wantExit: &transport.ExitError{Path: "/bin/hook", Args: []string{"run"}, Code: 1,
				Stderr: "*** tail" + pad}},
		{name: "short tail starting like the end of a value",
			args: args{err: &transport.ExitError{Path: "/bin/hook", Args: []string{"run"},
				Code: 1, Stderr: "def tail"}, masks: []string{"abcdef"}},
			wantText: "/bin/hook run: exit code 1: def tail",
			wantExit: &transport.ExitError{Path: "/bin/hook", Args: []string{"run"}, Code: 1,
				Stderr: "def tail"}},
		{name: "canceled",
			args: args{err: errors.Join(errors.New("run abc"), context.Canceled),
				masks: []string{"abc"}},
			wantText: "run ***\ncontext canceled", wantIs: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := maskError(tt.args.err, tt.args.masks)
			if tt.args.err == nil {
				if got != nil {
					t.Fatalf("maskError() = %v, want nil", got)
				}
				return
			}
			if got.Error() != tt.wantText {
				t.Errorf("maskError() = %q, want %q", got.Error(), tt.wantText)
			}
			var gotExit *transport.ExitError
			if errors.As(got, &gotExit) != (tt.wantExit != nil) {
				t.Fatalf("errors.As(*ExitError) = %v, want %v", gotExit, tt.wantExit)
			}
			if tt.wantExit != nil && !reflect.DeepEqual(gotExit, tt.wantExit) {
				t.Errorf("ExitError = %+v, want %+v", gotExit, tt.wantExit)
			}
			if tt.wantIs != nil && !errors.Is(got, tt.wantIs) {
				t.Errorf("errors.Is(%v) = false, want true", tt.wantIs)
			}
		})
	}
}
