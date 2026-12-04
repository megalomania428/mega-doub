// cspell:ignore testsource

package testsource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
)

func TestRegister(t *testing.T) {
	Register()
	Register()
	cfg := Source{SourceBase: config.SourceBase{Type: Type, ID: "data"}, Path: "/srv/data"}
	got, err := source.Build(cfg)
	if err != nil {
		t.Fatalf("source.Build() error = %v", err)
	}
	if got.ID() != "data" {
		t.Errorf("source.Build().ID() = %q, want data", got.ID())
	}
}

func Test_runner_Run(t *testing.T) {
	type fields struct {
		cfg Source
	}
	type args struct {
		// canceled runs with a canceled context.
		canceled bool
	}
	tests := []struct {
		name   string
		fields fields
		args   args
		want   *source.Report
		// wantErr is the text of the error, empty without one.
		wantErr string
		// wantSkip is the reason of the *source.SkipError, empty without one.
		wantSkip string
		// wantFile is the path of the written file below dst, empty without one.
		wantFile string
	}{
		{
			name:     "file",
			fields:   fields{cfg: Source{Path: "/srv/data"}},
			want:     &source.Report{Files: 1, Bytes: int64(len("/srv/data"))},
			wantFile: "srv/data",
		},
		{
			name:    "fail",
			fields:  fields{cfg: Source{Path: "/srv/data", Fail: "fake-failure"}},
			wantErr: "fake-failure",
		},
		{
			name:     "skip",
			fields:   fields{cfg: Source{Path: "/srv/data", Skip: "fake-reason"}},
			wantErr:  "skipped: fake-reason",
			wantSkip: "fake-reason",
		},
		{
			name:    "wait",
			fields:  fields{cfg: Source{Path: "/srv/data", Wait: true}},
			args:    args{canceled: true},
			wantErr: context.Canceled.Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.args.canceled {
				cancel()
			}
			dst := t.TempDir()
			r := runner{cfg: tt.fields.cfg}
			got, err := r.Run(ctx, &source.Runtime{}, dst)
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if gotErr != tt.wantErr {
				t.Errorf("runner.Run() error = %q, want %q", gotErr, tt.wantErr)
			}
			var skip *source.SkipError
			if errors.As(err, &skip) != (tt.wantSkip != "") ||
				skip != nil && skip.Reason != tt.wantSkip {
				t.Errorf("runner.Run() error = %v, want the skip %q", err, tt.wantSkip)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("runner.Run() = %+v, want %+v", got, tt.want)
			}
			entries, err := os.ReadDir(dst)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantFile == "" {
				if len(entries) != 0 {
					t.Errorf("dst holds %d entries, want none", len(entries))
				}
				return
			}
			data, err := os.ReadFile(filepath.Join(dst, tt.wantFile))
			if err != nil || string(data) != tt.fields.cfg.Path {
				t.Errorf("file %s = %q, error = %v, want %q", tt.wantFile, data, err,
					tt.fields.cfg.Path)
			}
		})
	}
}
