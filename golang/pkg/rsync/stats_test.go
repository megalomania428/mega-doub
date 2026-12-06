// cspell:ignore rsync

package rsync

import (
	"reflect"
	"strings"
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

func Test_lineWriter_Write(t *testing.T) {
	type args struct {
		writes []string
	}
	tests := []struct {
		name string
		args args
		// want are the lines after flush, wantWritten the lines before it.
		want        []string
		wantWritten []string
	}{
		{
			name:        "split lines",
			args:        args{writes: []string{"one\ntw", "o\r\nthree"}},
			want:        []string{"one", "two", "three"},
			wantWritten: []string{"one", "two"},
		},
		{
			name:        "empty lines are not passed",
			args:        args{writes: []string{"\n\na\n"}},
			want:        []string{"a"},
			wantWritten: []string{"a"},
		},
		{
			name:        "carriage returns end lines",
			args:        args{writes: []string{"a\rb\r\nc\n"}},
			want:        []string{"a", "b", "c"},
			wantWritten: []string{"a", "b", "c"},
		},
		{
			name:        "carriage return and line feed in different writes",
			args:        args{writes: []string{"a\r", "\nb\r", "\r", "c"}},
			want:        []string{"a", "b", "c"},
			wantWritten: []string{"a", "b"},
		},
		{
			name: "one byte at a time",
			args: args{writes: strings.Split("a\rb\r\nc\n\r\rd\r", "")},
			want: []string{"a", "b", "c", "d"}, wantWritten: []string{"a", "b", "c", "d"},
		},
		{
			name:        "progress without the final line end",
			args:        args{writes: []string{"  0%\r 50%\r100%"}},
			want:        []string{"  0%", " 50%", "100%"},
			wantWritten: []string{"  0%", " 50%"},
		},
		{
			name: "only line ends",
			args: args{writes: []string{"\r\n\r", "\n"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			w := &lineWriter{fn: func(line string) { got = append(got, line) }}
			for _, s := range tt.args.writes {
				if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
					t.Fatalf("lineWriter.Write() = %d, %v, want %d, nil", n, err, len(s))
				}
			}
			if !reflect.DeepEqual(got, tt.wantWritten) {
				t.Errorf("lines before flush = %q, want %q", got, tt.wantWritten)
			}
			w.flush()
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("lines = %q, want %q", got, tt.want)
			}
		})
	}
}
