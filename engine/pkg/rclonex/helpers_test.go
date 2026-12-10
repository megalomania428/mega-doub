// cspell:ignore fdst fsrc rclonex

package rclonex

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/operations"
)

// record is a record that recorder keeps.
type record struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

// recorder is a slog.Handler that keeps the records at or above its level. It is safe
// for concurrent use; WithAttrs and WithGroup are not used by the tests.
type recorder struct {
	level slog.Level
	mu    sync.Mutex
	kept  []record
}

// newRecorder returns a recorder with the level and a logger that writes to it.
func newRecorder(level slog.Level) (*recorder, *slog.Logger) {
	r := &recorder{level: level}
	return r, slog.New(r)
}

func (r *recorder) Enabled(_ context.Context, level slog.Level) bool {
	return level >= r.level
}

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	attrs := map[string]any{}
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kept = append(r.kept, record{level: rec.Level, msg: rec.Message, attrs: attrs})
	return nil
}

func (r *recorder) WithAttrs([]slog.Attr) slog.Handler {
	return r
}

func (r *recorder) WithGroup(string) slog.Handler {
	return r
}

// records returns the kept records with the msg.
func (r *recorder) records(msg string) []record {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []record
	for _, rec := range r.kept {
		if rec.msg == msg {
			found = append(found, rec)
		}
	}
	return found
}

// outputs returns the kept records rclone output whose field text is text.
func (r *recorder) outputs(text string) []record {
	var found []record
	for _, rec := range r.records(msgOutput) {
		if rec.attrs[keyText] == text {
			found = append(found, rec)
		}
	}
	return found
}

// objects returns the kept records rclone output whose field object is object.
func (r *recorder) objects(object string) []record {
	var found []record
	for _, rec := range r.records(msgOutput) {
		if rec.attrs[keyObject] == object {
			found = append(found, rec)
		}
	}
	return found
}

// openSession opens a session in the background context and closes it at the end of the
// test.
func openSession(t *testing.T, opts ...SessionOption) *Session {
	t.Helper()
	s, err := Open(context.Background(), opts...)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return s
}

// newFs puts the backend typ with the values in the section of the session and opens the
// root of it in the context of the session.
func newFs(t *testing.T, s *Session, typ, root string, values map[string]string) fs.Fs {
	t.Helper()
	config.FileSetValue(s.Name(), "type", typ)
	for key, value := range values {
		config.FileSetValue(s.Name(), key, value)
	}
	f, err := fs.NewFs(s.Context(), s.Name()+":"+root)
	if err != nil {
		t.Fatalf("NewFs(%s:%s) error = %v", s.Name(), root, err)
	}
	return f
}

// memoryRoot is a bucket of the backend memory of its own for the test, also in a
// repeated run with -count: the backend keeps the buckets in a variable of the process.
// The name comes from the parent of t.TempDir, the directory of the test with a random
// suffix; the base of t.TempDir is only a counter like 001, the same in every test.
func memoryRoot(t *testing.T) string {
	return "rclonex-" + strings.ToLower(filepath.Base(filepath.Dir(t.TempDir())))
}

// writeFile writes a file of size bytes with the name in dir and returns the content.
func writeFile(t *testing.T, dir, name string, size int) []byte {
	t.Helper()
	data := bytes.Repeat([]byte("x"), size)
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

// copyFile copies the file name of the local directory src to fdst in the context of the
// session and returns how long the copy took.
func copyFile(t *testing.T, s *Session, fdst fs.Fs, src, name string) time.Duration {
	t.Helper()
	fsrc, err := fs.NewFs(s.Context(), src)
	if err != nil {
		t.Fatalf("NewFs(%s) error = %v", src, err)
	}
	start := time.Now()
	if err := operations.CopyFile(s.Context(), fdst, fsrc, name, name); err != nil {
		t.Fatalf("CopyFile(%s) error = %v", name, err)
	}
	return time.Since(start)
}

// setStatsInterval sets statsInterval for the test.
func setStatsInterval(t *testing.T, interval time.Duration) {
	old := statsInterval
	statsInterval = interval
	t.Cleanup(func() { statsInterval = old })
}
