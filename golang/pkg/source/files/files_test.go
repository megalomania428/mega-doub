// cspell:ignore rsync

package files

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// skipOrFail skips the test; in GitHub Actions the test fails instead.
func skipOrFail(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// requirePrograms skips the test when a program is not in PATH; in GitHub Actions the
// test fails instead.
func requirePrograms(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not in PATH: %v", name, err))
		}
	}
}

// logRecorder keeps the JSON records of its logger.
type logRecorder struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write stores the output of the handler.
func (r *logRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

// logger returns a logger of every level that writes into the recorder.
func (r *logRecorder) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(r, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// records returns the records with the message msg, numbers as float64.
func (r *logRecorder) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(r.buf.Bytes()))
	for scanner.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatalf("decode record %q: %v", scanner.Text(), err)
		}
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

// script is an executable sh program a test writes.
type script struct {
	path string
	body string
}

// write writes the program with the mode 0755.
func (s script) write(t *testing.T) string {
	t.Helper()
	if err := os.WriteFile(s.path, []byte("#!/bin/sh\n"+s.body), 0o755); err != nil {
		t.Fatal(err)
	}
	return s.path
}

func ptr[T any](v T) *T {
	return &v
}

func TestRegister(t *testing.T) {
	Register()
	Register()
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := "targets:\n" +
		"  - name: web\n" +
		"    transport: ssh\n" +
		"    host: web.example.invalid\n" +
		"    user: backup\n" +
		"    known_hosts: /etc/mega-doub/known_hosts\n" +
		"    auth: [password]\n" +
		"    sources:\n" +
		"      - type: files\n" +
		"        id: etc\n" +
		"        paths: [/etc]\n" +
		"        args: [-n]\n" +
		"      - type: files\n" +
		"        id: www\n" +
		"        paths: [/var/www]\n" +
		"        args: []\n" +
		"      - type: files\n" +
		"        id: srv\n" +
		"        paths: [/srv]\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	var got []string
	for _, p := range config.Validate(loaded).Problems {
		if strings.HasPrefix(p.Path, "targets[0].sources[") {
			got = append(got, p.Path+": "+p.Message)
		}
	}
	want := []string{
		"targets[0].sources[0]: files over ssh needs auth agent or key",
		"targets[0].sources[0].args[0]: option -n is not allowed",
		"targets[0].sources[1]: files over ssh needs auth agent or key",
		"targets[0].sources[2]: files over ssh needs auth agent or key",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("source problems = %q, want %q", got, want)
	}
	sources := loaded.Config.Targets[0].Sources
	args := make([][]string, len(sources))
	for i, cfg := range sources {
		c, ok := cfg.(Config)
		if !ok {
			t.Fatalf("source %d is %T, want Config", i, cfg)
		}
		args[i] = c.Args
	}
	if !reflect.DeepEqual(args, [][]string{{"-n"}, {}, nil}) {
		t.Errorf("args = %#v, want [-n], an empty list and nil", args)
	}
	built, err := source.Build(sources[0])
	if err != nil {
		t.Fatalf("source.Build() error = %v", err)
	}
	if built.ID() != "etc" {
		t.Errorf("ID() = %q, want etc", built.ID())
	}
}
