// cspell:ignore ETXTBSY

package executable

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

func TestWrite(t *testing.T) {
	type args struct {
		path   string
		script string
	}
	tests := []struct {
		name      string
		args      args
		programs  int
		neighbors int
		wantErr   bool
	}{
		{
			name:     "absent directory",
			args:     args{path: "absent/program", script: "#!/bin/sh\n"},
			programs: 1,
			wantErr:  true,
		},
		{
			// With os.WriteFile alone some of the programs fail with ETXTBSY.
			name:      "starts of other processes",
			args:      args{path: "program", script: "#!/bin/sh\nexit 0\n"},
			programs:  300,
			neighbors: 8,
		},
	}
	neighbor, err := exec.LookPath("true")
	switch {
	case err != nil && os.Getenv("GITHUB_ACTIONS") == "true":
		t.Fatalf("the program true: %v", err)
	case err != nil:
		t.Skipf("the program true: %v", err)
	}
	const writers = 4
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(writers))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			var stop atomic.Bool
			var others, group sync.WaitGroup
			for range tt.neighbors {
				others.Go(func() {
					for !stop.Load() {
						if err := exec.Command(neighbor).Run(); err != nil {
							t.Errorf("neighbor: %v", err)
							return
						}
					}
				})
			}
			var next atomic.Int64
			for range writers {
				group.Go(func() {
					for i := next.Add(1); i <= int64(tt.programs); i = next.Add(1) {
						path := filepath.Join(dir, fmt.Sprintf("%s-%d", tt.args.path, i))
						err := Write(path, tt.args.script)
						if (err != nil) != tt.wantErr {
							t.Errorf("Write() error = %v, wantErr %v", err, tt.wantErr)
							return
						}
						if err != nil {
							continue
						}
						if err := exec.Command(path).Run(); err != nil {
							t.Errorf("program %d: %v", i, err)
							return
						}
					}
				})
			}
			group.Wait()
			stop.Store(true)
			others.Wait()
		})
	}
}
