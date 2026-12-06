//go:build integration && linux

package integration

// cspell:ignore sshd

import (
	"reflect"
	"testing"
)

func Test_parseStat(t *testing.T) {
	type args struct {
		data string
	}
	tests := []struct {
		name    string
		args    args
		want    procStat
		wantErr bool
	}{
		{
			name: "plain name",
			args: args{data: "1234 (rsync) S 1200 1234 1100 0 -1 4194304 100 0 0 0 1 2 " +
				"0 0 20 0 1 0 987654 1000 2\n"},
			want: procStat{pid: 1234, name: "rsync", state: "S", ppid: 1200, pgid: 1234,
				start: 987654},
		},
		{
			name: "name with spaces and parentheses",
			args: args{data: "77 (a (b) c) Z 1 70 70 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 5\n"},
			want: procStat{pid: 77, name: "a (b) c", state: "Z", ppid: 1, pgid: 70,
				start: 5},
		},
		{
			name:    "no name",
			args:    args{data: "77 S 1 70"},
			wantErr: true,
		},
		{
			name:    "too short",
			args:    args{data: "77 (sh) S 1"},
			wantErr: true,
		},
		{
			name:    "without the start time",
			args:    args{data: "77 (sh) S 1 70 70 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0\n"},
			wantErr: true,
		},
		{
			name:    "parent is not a number",
			args:    args{data: "77 (sh) S x 70 70 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 5\n"},
			wantErr: true,
		},
		{
			name:    "start time is not a number",
			args:    args{data: "77 (sh) S 1 70 70 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 x\n"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseStat(tt.args.data)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseStat() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseStat() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_descendants(t *testing.T) {
	stats := []procStat{
		{pid: 1, ppid: 0, pgid: 1},
		{pid: 10, ppid: 1, pgid: 10},
		{pid: 11, ppid: 10, pgid: 11},
		{pid: 12, ppid: 11, pgid: 11},
		{pid: 20, ppid: 1, pgid: 20},
		{pid: 21, ppid: 20, pgid: 21},
		{pid: 30, ppid: 1, pgid: 30},
	}
	type args struct {
		stats []procStat
		roots []int
	}
	tests := []struct {
		name string
		args args
		want []procStat
	}{
		{
			name: "children and grandchildren of two roots",
			args: args{stats: stats, roots: []int{10, 20}},
			want: []procStat{
				{pid: 11, ppid: 10, pgid: 11},
				{pid: 21, ppid: 20, pgid: 21},
				{pid: 12, ppid: 11, pgid: 11},
			},
		},
		{
			name: "root without children",
			args: args{stats: stats, roots: []int{30}},
		},
		{
			name: "no roots",
			args: args{stats: stats},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := descendants(tt.args.stats, tt.args.roots...)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("descendants() = %v, want %v", got, tt.want)
			}
		})
	}
}
