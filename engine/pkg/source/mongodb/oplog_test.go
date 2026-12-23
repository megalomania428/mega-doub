// cspell:ignore oplog

package mongodb

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/source"
)

func TestPlace(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, oplogFile)
	// The mode of a file of mongodump under the umask 022.
	if err := os.WriteFile(src, []byte("oplog"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(src, 0o644); err != nil {
		t.Fatal(err)
	}
	art, err := place(context.Background(), src, dst)
	if err != nil {
		t.Fatalf("place() error = %v", err)
	}
	want := source.Artifact{Path: dst, Kind: source.KindStream, Bytes: 5}
	if art != want {
		t.Errorf("place() = %+v, want %+v", art, want)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode of %s = %o, want 600", dst, mode)
	}
	if got, want := entryNames(t, dir), []string{oplogFile}; !slices.Equal(got, want) {
		t.Errorf("entries after place() = %q, want %q", got, want)
	}
}

func TestPlace_canceled(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, oplogFile)
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	// The cancel comes during the sync of a big file.
	defer func(sync func(*os.File) error) { syncFile = sync }(syncFile)
	syncFile = func(f *os.File) error {
		cancel()
		return f.Sync()
	}
	if _, err := place(ctx, src, dst); !errors.Is(err, context.Canceled) {
		t.Errorf("place() with a canceled context error = %v, want %v", err,
			context.Canceled)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "old" {
		t.Errorf("%s after the canceled place() = %q, %v, want %q", dst, data, err, "old")
	}
	if _, err := os.Stat(src); err != nil {
		t.Errorf("source of the canceled place(): %v, want it kept", err)
	}
}

func TestPublishOplog_stillRunning(t *testing.T) {
	dst := t.TempDir()
	key, err := physical(dst, "app")
	if err != nil {
		t.Fatal(err)
	}
	// The part of an instance of the directory of app that did not stop.
	part := filepath.Join(dst, "app.part")
	if err := os.Mkdir(part, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(part, "c.bson"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, oplogFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	running.Store(key, struct{}{})
	defer running.Delete(key)
	_, err = publishOplog(context.Background(), nil, slog.New(slog.DiscardHandler), dst,
		out, []string{"app"}, map[string]plan{"app": {selected: func(string) bool {
			return true
		}}})
	if !errors.Is(err, errStillRunning) {
		t.Errorf("publishOplog() of a running database error = %v, want %v", err,
			errStillRunning)
	}
	if got, want := entryNames(t, part), []string{"c.bson"}; !slices.Equal(got, want) {
		t.Errorf("entries of the part = %q, want %q", got, want)
	}
	if _, ok := running.Load(key); !ok {
		t.Error("publishOplog() freed the key of the running database")
	}
}

func TestClaim(t *testing.T) {
	dst := t.TempDir()
	release, err := claim(dst, "app")
	if err != nil {
		t.Fatalf("claim() error = %v", err)
	}
	if _, err := claim(dst, "app"); !errors.Is(err, errStillRunning) {
		t.Errorf("second claim() error = %v, want %v", err, errStillRunning)
	}
	release()
	release, err = claim(dst, "app")
	if err != nil {
		t.Fatalf("claim() after the release error = %v", err)
	}
	release()
}

func TestEndLeft(t *testing.T) {
	dst := t.TempDir()
	stage, err := dump.Create(filepath.Join(dst, stageName),
		dump.WithKind(source.KindTree), dump.WithDir(), dump.WithEmpty())
	if err != nil {
		t.Fatal(err)
	}
	// A late write of the instance that did not stop.
	if err := os.WriteFile(filepath.Join(stage.Part(), "late.bson"), []byte("x"),
		0o600); err != nil {
		t.Fatal(err)
	}
	key, err := physicalName(dst, stageName)
	if err != nil {
		t.Fatal(err)
	}
	running.Store(key, struct{}{})
	defer running.Delete(key)
	rec := &records{}
	endLeft(slog.New(rec), stage, key)()
	if got := entryNames(t, dst); len(got) != 0 {
		t.Errorf("entries of dst after the end = %q, want none", got)
	}
	if _, ok := running.Load(key); ok {
		t.Error("the key is taken after the end")
	}
	if rec.has(msgLeftPart) {
		t.Errorf("the end records %q after the removal", msgLeftPart)
	}
}

// keyAborter is an aborter that notes whether the key was taken during Abort.
type keyAborter struct {
	key  string
	held bool
	err  error
}

func (a *keyAborter) Abort() error {
	_, a.held = running.Load(a.key)
	return a.err
}

func TestEndLeft_order(t *testing.T) {
	key := filepath.Join(t.TempDir(), stageName)
	running.Store(key, struct{}{})
	defer running.Delete(key)
	a := &keyAborter{key: key}
	endLeft(slog.New(&records{}), a, key)()
	if !a.held {
		t.Error("the key was free during the removal of the part")
	}
	if _, ok := running.Load(key); ok {
		t.Error("the key is taken after the end")
	}
}

func TestEndLeft_abortFails(t *testing.T) {
	key := filepath.Join(t.TempDir(), stageName)
	running.Store(key, struct{}{})
	defer running.Delete(key)
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	endLeft(log, &keyAborter{key: key, err: errors.New("remove part: busy")}, key)()
	want := `level=ERROR msg="` + msgLeftPart + `" error="remove part: busy"`
	if !strings.Contains(out.String(), want) {
		t.Errorf("records of the end = %q, want %q", out.String(), want)
	}
	if _, ok := running.Load(key); ok {
		t.Error("the key is taken after the end")
	}
}
