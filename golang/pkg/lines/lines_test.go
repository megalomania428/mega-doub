package lines

import (
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestWriter_Write(t *testing.T) {
	type args struct {
		writes []string
	}
	tests := []struct {
		name string
		args args
		// want are the lines after Flush, wantWritten the lines before it.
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
			w := NewWriter(func(line string) { got = append(got, line) })
			for _, s := range tt.args.writes {
				if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
					t.Fatalf("Writer.Write() = %d, %v, want %d, nil", n, err, len(s))
				}
			}
			if !reflect.DeepEqual(got, tt.wantWritten) {
				t.Errorf("lines before Flush = %q, want %q", got, tt.wantWritten)
			}
			w.Flush()
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("lines = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWriter_Flush(t *testing.T) {
	// Run with -race: Write and Flush of two goroutines share the buffer.
	t.Run("concurrent with Write", func(t *testing.T) {
		var got []string
		w := NewWriter(func(line string) { got = append(got, line) })
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				for range 100 {
					_, _ = w.Write([]byte("ab"))
					w.Flush()
				}
			})
		}
		wg.Wait()
		w.Flush()
		if all := strings.Join(got, ""); all != strings.Repeat("ab", 200) {
			t.Errorf("lines joined = %q, want 200 times ab", all)
		}
	})
}
