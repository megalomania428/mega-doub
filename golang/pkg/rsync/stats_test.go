// cspell:ignore rsync

package rsync

import (
	"reflect"
	"testing"
)

func Test_stats_parse(t *testing.T) {
	type args struct {
		lines []string
	}
	tests := []struct {
		name     string
		args     args
		want     stats
		taken    []bool
		complete bool
	}{
		{
			name: "without separators",
			args: args{lines: []string{
				"",
				"Number of files: 7 (reg: 3, dir: 3, link: 1)",
				"Number of created files: 7 (reg: 3, dir: 3, link: 1)",
				"Number of deleted files: 0",
				"Number of regular files transferred: 3",
				"Total file size: 2000017 bytes",
				"Total transferred file size: 2000011 bytes",
				"Literal data: 2000011 bytes",
				"sent 2000871 bytes  received 99 bytes  4001940.00 bytes/sec",
			}},
			want: stats{files: 3, transferredFiles: 3, bytes: 2000017,
				transferredBytes: 2000011, seen: seenAll},
			taken:    []bool{false, true, false, false, true, true, true, false, false},
			complete: true,
		},
		{
			name: "with separators",
			args: args{lines: []string{
				"Number of files: 1,007 (reg: 1,003, dir: 3, link: 1)",
				"Number of regular files transferred: 3",
				"Total file size: 2,000,017 bytes",
				"Total transferred file size: 2,000,011 bytes",
			}},
			want:  stats{transferredFiles: 3, seen: seenTransferredFiles},
			taken: []bool{false, true, false, false},
		},
		{
			name: "no regular files",
			args: args{lines: []string{
				"Number of files: 1 (dir: 1)",
				"Number of regular files transferred: 0",
				"Total file size: 0 bytes",
				"Total transferred file size: 0 bytes",
			}},
			want:     stats{seen: seenAll},
			taken:    []bool{true, true, true, true},
			complete: true,
		},
		{
			name:  "empty selection",
			args:  args{lines: []string{"Number of files: 0"}},
			want:  stats{seen: seenFiles},
			taken: []bool{true},
		},
		{
			name:  "no statistics",
			args:  args{lines: []string{"sending incremental file list", "a.txt"}},
			taken: []bool{false, false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s stats
			taken := make([]bool, len(tt.args.lines))
			for i, line := range tt.args.lines {
				taken[i] = s.parse(line)
			}
			if !reflect.DeepEqual(taken, tt.taken) {
				t.Errorf("stats.parse() = %v, want %v", taken, tt.taken)
			}
			if !reflect.DeepEqual(s, tt.want) {
				t.Errorf("stats = %+v, want %+v", s, tt.want)
			}
			if got := s.complete(); got != tt.complete {
				t.Errorf("stats.complete() = %v, want %v", got, tt.complete)
			}
		})
	}
}
