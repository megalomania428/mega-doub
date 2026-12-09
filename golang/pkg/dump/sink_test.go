package dump_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/dump"
)

// failWriter fails every write with err after it took ok writes.
type failWriter struct {
	ok  int
	err error
	buf bytes.Buffer
}

func (w *failWriter) Write(p []byte) (int, error) {
	if w.ok == 0 {
		return 0, w.err
	}
	w.ok--
	return w.buf.Write(p)
}

func TestSink_Write(t *testing.T) {
	errDisk := errors.New("disk full")
	tests := []struct {
		name    string
		sinkOf  string
		first   *failWriter
		second  *failWriter
		writes  []string
		wantErr string
		// want are the bytes that the first and the second writer took.
		want       [2]string
		wantCancel int
	}{
		{
			name:   "all writes pass",
			first:  &failWriter{ok: 9},
			second: &failWriter{ok: 9},
			writes: []string{"ab", "cd"},
			want:   [2]string{"abcd", "abcd"},
		},
		{
			name:       "first failed write without a name",
			first:      &failWriter{ok: 1, err: errDisk},
			second:     &failWriter{ok: 9},
			writes:     []string{"ab", "cd", "ef"},
			wantErr:    "disk full",
			want:       [2]string{"ab", "ab"},
			wantCancel: 1,
		},
		{
			name:       "failed second writer with a name",
			sinkOf:     "base.tar",
			first:      &failWriter{ok: 9},
			second:     &failWriter{ok: 0, err: errDisk},
			writes:     []string{"ab", "cd"},
			wantErr:    "base.tar: disk full",
			want:       [2]string{"ab", ""},
			wantCancel: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			canceled := 0
			s := dump.NewSink(func() { canceled++ }, tt.sinkOf, tt.first, tt.second)
			for _, p := range tt.writes {
				if n, err := s.Write([]byte(p)); n != len(p) || err != nil {
					t.Fatalf("Sink.Write() = %d, %v, want %d, nil", n, err, len(p))
				}
			}
			err := s.Err()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("Sink.Err() = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr ||
				!errors.Is(err, errDisk)):
				t.Errorf("Sink.Err() = %v, want %q wrapping %v", err, tt.wantErr, errDisk)
			}
			got := [2]string{tt.first.buf.String(), tt.second.buf.String()}
			if got != tt.want {
				t.Errorf("written = %q, want %q", got, tt.want)
			}
			if canceled != tt.wantCancel {
				t.Errorf("cancel called %d times, want %d", canceled, tt.wantCancel)
			}
		})
	}
}
