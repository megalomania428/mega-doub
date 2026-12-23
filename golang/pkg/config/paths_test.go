package config_test

import (
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
)

func TestWithin(t *testing.T) {
	type args struct {
		parent string
		child  string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{name: "equal", args: args{parent: "/var/a", child: "/var/a"}, want: true},
		{name: "equal after cleaning", args: args{parent: "/var/a/", child: "/var//a/."},
			want: true},
		{name: "inside", args: args{parent: "/var/a", child: "/var/a/b/c"}, want: true},
		{name: "inside the root", args: args{parent: "/", child: "/var"}, want: true},
		{name: "holds", args: args{parent: "/var/a/b", child: "/var/a"}, want: false},
		{name: "sibling with the prefix", args: args{parent: "/var/a", child: "/var/ab"},
			want: false},
		{name: "out through dot-dot", args: args{parent: "/var/a", child: "/var/a/../b"},
			want: false},
		{name: "dot-dot prefix of a name", args: args{parent: "/var/a",
			child: "/var/a/..b"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := config.Within(tt.args.parent, tt.args.child); got != tt.want {
				t.Errorf("Within(%q, %q) = %v, want %v", tt.args.parent, tt.args.child,
					got, tt.want)
			}
		})
	}
}
