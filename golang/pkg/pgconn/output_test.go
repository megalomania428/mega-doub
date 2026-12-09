// cspell:ignore dumpall pgconn

package pgconn_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/pgconn"
)

func TestOutput(t *testing.T) {
	type args struct {
		level   slog.Level
		program string
		stream  string
		args    []any
	}
	tests := []struct {
		name string
		args args
		// want are the keys of the record in their order, wantLevel its level.
		want      []string
		wantLevel string
	}{
		{
			name:      "stderr",
			args:      args{level: slog.LevelInfo, program: "pg_dumpall", stream: "stderr"},
			want:      []string{"level", "msg", "program", "stream", "line"},
			wantLevel: "INFO",
		},
		{
			name: "stdout with an item first",
			args: args{level: slog.LevelDebug, program: "pg_dump", stream: "stdout",
				args: []any{"item", "app"}},
			want:      []string{"level", "msg", "item", "program", "stream", "line"},
			wantLevel: "DEBUG",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{
				Level: slog.LevelDebug,
				ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
					if a.Key == slog.TimeKey {
						return slog.Attr{}
					}
					return a
				}}))
			write := pgconn.Output(log, tt.args.level, tt.args.program, tt.args.stream,
				tt.args.args...)
			write("one")
			write("two")
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != 2 {
				t.Fatalf("records = %q, want 2", lines)
			}
			for i, line := range lines {
				var keys []string
				dec := json.NewDecoder(strings.NewReader(line))
				if _, err := dec.Token(); err != nil {
					t.Fatalf("decode record %q: %v", line, err)
				}
				rec := map[string]any{}
				for dec.More() {
					tok, err := dec.Token()
					if err != nil {
						t.Fatalf("decode record %q: %v", line, err)
					}
					var v any
					if err := dec.Decode(&v); err != nil {
						t.Fatalf("decode record %q: %v", line, err)
					}
					keys = append(keys, tok.(string))
					rec[tok.(string)] = v
				}
				if !reflect.DeepEqual(keys, tt.want) {
					t.Errorf("keys = %q, want %q", keys, tt.want)
				}
				want := map[string]any{"level": tt.wantLevel, "msg": "postgres output",
					"program": tt.args.program, "stream": tt.args.stream,
					"line": []string{"one", "two"}[i]}
				if len(tt.args.args) > 0 {
					want["item"] = "app"
				}
				if !reflect.DeepEqual(rec, want) {
					t.Errorf("record = %v, want %v", rec, want)
				}
			}
		})
	}
}
