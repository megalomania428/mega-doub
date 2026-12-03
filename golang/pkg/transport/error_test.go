package transport

import (
	"strings"
	"testing"
)

func TestExitError_Error(t *testing.T) {
	type fields struct {
		Path   string
		Args   []string
		Code   int
		Stderr string
	}
	tests := []struct {
		name   string
		fields fields
		want   string
	}{
		{
			name: "with tail",
			fields: fields{
				Path: "rsync", Args: []string{"-a", "/src"}, Code: 23, Stderr: "failed\n",
			},
			want: "rsync -a /src: exit code 23: failed",
		},
		{
			name: "CRLF tail",
			fields: fields{
				Path: "sh", Args: []string{"-c", "exit 4"}, Code: 4, Stderr: "bad\r\n",
			},
			want: "sh -c exit 4: exit code 4: bad",
		},
		{
			name: "LF tail",
			fields: fields{
				Path: "sh", Args: []string{"-c", "exit 4"}, Code: 4, Stderr: "bad\n",
			},
			want: "sh -c exit 4: exit code 4: bad",
		},
		{
			name:   "only CRLF",
			fields: fields{Path: "false", Code: 1, Stderr: "\r\n\r\n"},
			want:   "false: exit code 1",
		},
		{
			name:   "empty tail",
			fields: fields{Path: "false", Code: 1},
			want:   "false: exit code 1",
		},
		{
			name: "only newlines",
			fields: fields{
				Path: "sh", Args: []string{"-c", "exit 2"}, Code: 2, Stderr: "\n\n",
			},
			want: "sh -c exit 2: exit code 2",
		},
		{
			name:   "signal",
			fields: fields{Path: "sleep", Args: []string{"9"}, Code: -1, Stderr: "a\nb"},
			want:   "sleep 9: exit code -1: a\nb",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &ExitError{
				Path:   tt.fields.Path,
				Args:   tt.fields.Args,
				Code:   tt.fields.Code,
				Stderr: tt.fields.Stderr,
			}
			if got := e.Error(); got != tt.want {
				t.Errorf("ExitError.Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_tailBuffer_String(t *testing.T) {
	tests := []struct {
		name   string
		writes []string
		want   string
	}{
		{name: "short", writes: []string{"ab", "c"}, want: "abc"},
		{
			name:   "cut to the limit",
			writes: []string{strings.Repeat("a", 1000), strings.Repeat("b", 2048)},
			want:   strings.Repeat("b", 2048),
		},
		{
			name:   "cut inside a rune",
			writes: []string{strings.Repeat("é", 1024), "x"},
			want:   strings.Repeat("é", 1023) + "x",
		},
		{
			name:   "one large write",
			writes: []string{"z" + strings.Repeat("c", 4096)},
			want:   strings.Repeat("c", 2048),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b tailBuffer
			for _, w := range tt.writes {
				if n, err := b.Write([]byte(w)); n != len(w) || err != nil {
					t.Fatalf("Write() = %d, %v", n, err)
				}
			}
			if got := b.String(); got != tt.want {
				t.Errorf("tailBuffer.String() = %q, want %q", got, tt.want)
			}
		})
	}
}
