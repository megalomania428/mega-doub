// cspell:ignore doub esac

package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// recordEnv appends the phase, the scope and the variables T and A of a hook to the
// file of the first argument.
const recordEnv = `printf '%s %s %s %s %s %s %s\n' "$MEGA_DOUB_PHASE" \
"$MEGA_DOUB_INSTANCE" "$MEGA_DOUB_RUN_ID" "$MEGA_DOUB_TARGET" "$MEGA_DOUB_SOURCE" \
"$T" "$A" >> "$1"`

// testMarker returns the marker of a killed run for the target and the source whose
// post hook runs command locally.
func testMarker(target, source string, command []string) markerData {
	return markerData{Version: markerVersion, Instance: "old-instance", RunID: "old-run",
		Target: target, Source: source, Started: time.Now().UTC(),
		Post: markerHook{Command: command, Timeout: "1m0s", RunOn: RunOnLocal,
			Env: []string{}},
		TargetVars: map[string]string{"T": "t-" + target},
		Vars:       map[string]string{"A": "a-" + source}, Masks: []string{}}
}

// putMarker writes data to its marker path in dir and returns the path.
func putMarker(t *testing.T, dir string, data markerData) string {
	t.Helper()
	content, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	path := markerPath(dir, data.Target, data.Source)
	if err := writeMarker(path, content, false); err != nil {
		t.Fatal(err)
	}
	return path
}

// putFile writes content to the file rel in dir with its missing directories.
func putFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// putRunOn writes the marker of the target t1 whose post hook has the JSON value runOn
// in run_on and returns its path.
func putRunOn(t *testing.T, dir string, post []string, runOn string) string {
	t.Helper()
	content, err := json.Marshal(testMarker("t1", "", post))
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(content, []byte(`"run_on":"local"`),
		[]byte(`"run_on":`+runOn), 1)
	if bytes.Equal(changed, content) {
		t.Fatalf("marker %s has no run_on to change", content)
	}
	return putFile(t, dir, "t1.json", string(changed))
}

// closeCounter is a local transport that counts its closes.
type closeCounter struct {
	transport.Transport
	closes *atomic.Int32
}

// Close implements transport.Transport.
func (c closeCounter) Close() error {
	c.closes.Add(1)
	return nil
}

// recoverySetup is what a case of TestRecover builds: the markers that must stay and
// the errors of the factory by the target.
type recoverySetup struct {
	stay        []string
	factoryErrs map[string]error
	masks       []string
}

func TestRecover(t *testing.T) {
	requirePrograms(t, "sh")
	type args struct {
		build func(t *testing.T, dir string, post []string) recoverySetup
	}
	tests := []struct {
		name          string
		args          args
		want          []string
		wantLines     []string
		wantRecovered []string
		wantFailed    []string
		wantError     string
		wantFactory   []string
	}{
		{name: "sources first, then targets", args: args{build: func(t *testing.T,
			dir string, post []string) recoverySetup {
			putMarker(t, dir, testMarker("t2", "", post))
			putMarker(t, dir, testMarker("t1", "", post))
			putMarker(t, dir, testMarker("t2", "s2", post))
			putMarker(t, dir, testMarker("t1", "s1", post))
			return recoverySetup{}
		}}, wantLines: []string{
			"recovery old-instance old-run t1 s1 t-t1 a-s1",
			"recovery old-instance old-run t2 s2 t-t2 a-s2",
			"recovery old-instance old-run t1  t-t1 a-",
			"recovery old-instance old-run t2  t-t2 a-"},
			wantRecovered: []string{"t1/s1.json", "t2/s2.json", "t1.json", "t2.json"},
			wantFactory:   []string{"t1", "t2"}},
		{name: "failed post of a source", args: args{build: func(t *testing.T,
			dir string, post []string) recoverySetup {
			failed := append(slices.Clone(post), "fail")
			stay := putMarker(t, dir, testMarker("t1", "s1", failed))
			putMarker(t, dir, testMarker("t1", "", post))
			return recoverySetup{stay: []string{stay}}
		}}, want: []string{"t1"}, wantLines: []string{
			"recovery old-instance old-run t1 s1 t-t1 a-s1",
			"recovery old-instance old-run t1  t-t1 a-"},
			wantRecovered: []string{"t1.json"}, wantFailed: []string{"t1/s1.json"},
			wantError: "exit code 3", wantFactory: []string{"t1"}},
		{name: "unreadable marker", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			stay := putFile(t, dir, "t1.json", "{")
			putMarker(t, dir, testMarker("t2", "", post))
			return recoverySetup{stay: []string{stay}}
		}}, want: []string{"t1"},
			wantLines:     []string{"recovery old-instance old-run t2  t-t2 a-"},
			wantRecovered: []string{"t2.json"}, wantFailed: []string{"t1.json"},
			wantError: "unexpected end of JSON input", wantFactory: []string{"t2"}},
		{name: "unknown version", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			data := testMarker("t1", "", post)
			data.Version = 2
			return recoverySetup{stay: []string{putMarker(t, dir, data)}}
		}}, want: []string{"t1"}, wantFailed: []string{"t1.json"},
			wantError: "unknown version 2"},
		{name: "unknown field", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			content, err := json.Marshal(testMarker("t1", "", post))
			if err != nil {
				t.Fatal(err)
			}
			content = bytes.Replace(content, []byte(`{`), []byte(`{"extra":1,`), 1)
			return recoverySetup{stay: []string{putFile(t, dir, "t1.json",
				string(content))}}
		}}, want: []string{"t1"}, wantFailed: []string{"t1.json"},
			wantError: `unknown field "extra"`},
		{name: "run_on null", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			return recoverySetup{stay: []string{putRunOn(t, dir, post, `null`)}}
		}}, want: []string{"t1"}, wantFailed: []string{"t1.json"},
			wantError: "run_on"},
		{name: "run_on empty", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			return recoverySetup{stay: []string{putRunOn(t, dir, post, `""`)}}
		}}, want: []string{"t1"}, wantFailed: []string{"t1.json"},
			wantError: "run_on"},
		{name: "run_on unknown", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			return recoverySetup{stay: []string{putRunOn(t, dir, post, `"remote"`)}}
		}}, want: []string{"t1"}, wantFailed: []string{"t1.json"},
			wantError: "run_on"},
		{name: "marker of another path", args: args{build: func(t *testing.T,
			dir string, post []string) recoverySetup {
			content, err := json.Marshal(testMarker("t9", "", post))
			if err != nil {
				t.Fatal(err)
			}
			return recoverySetup{stay: []string{putFile(t, dir, "t1.json",
				string(content))}}
		}}, want: []string{"t1"}, wantFailed: []string{"t1.json"},
			wantError: "does not match its path"},
		{name: "factory error", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			stay := putMarker(t, dir, testMarker("t1", "", post))
			return recoverySetup{stay: []string{stay},
				factoryErrs: map[string]error{"t1": errors.New("unknown target")}}
		}}, want: []string{"t1"}, wantFailed: []string{"t1.json"},
			wantError: "unknown target", wantFactory: []string{"t1"}},
		{name: "symbolic link", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			linked := putMarker(t, t.TempDir(), testMarker("t1", "", post))
			link := filepath.Join(dir, "t1.json")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(linked, link); err != nil {
				t.Fatal(err)
			}
			return recoverySetup{stay: []string{link, linked}}
		}}, want: []string{"t1"}, wantFailed: []string{"t1.json"},
			wantError: "not a regular file"},
		{name: "other entries", args: args{build: func(t *testing.T, dir string,
			_ []string) recoverySetup {
			return recoverySetup{stay: []string{putFile(t, dir, "README", "x"),
				putFile(t, dir, ".t1.json.tmp-1", "{"),
				putFile(t, dir, "t1/notes.txt", "x"),
				putFile(t, dir, ".hidden/s1.json", "{"),
				putFile(t, dir, "t1/.s1.json.tmp-2", "{")}}
		}}},
		{name: "masks", args: args{build: func(t *testing.T, dir string,
			post []string) recoverySetup {
			data := testMarker("t1", "", append(slices.Clone(post), "secret"))
			data.Masks = []string{"secret-x5"}
			stay := putMarker(t, dir, data)
			other := putMarker(t, dir, testMarker("t2", "", post))
			return recoverySetup{stay: []string{stay, other}, masks: []string{"secret-x8"},
				factoryErrs: map[string]error{"t2": errors.New("no secret-x8")}}
		}}, want: []string{"t1", "t2"}, wantLines: []string{
			"recovery old-instance old-run t1  t-t1 a-"},
			wantFailed: []string{"t1.json", "t2.json"}, wantError: "***",
			wantFactory: []string{"t1", "t2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			// The second argument fail makes the post hook fail with the code 3, secret
			// makes it print a masked value to stderr and fail.
			post := []string{script(t, recordEnv+`
case "$2" in
fail) exit 3 ;;
secret) echo 'value secret-x5' >&2; exit 3 ;;
esac`), out}
			dir := filepath.Join(t.TempDir(), "hooks")
			setup := tt.args.build(t, dir, post)
			var (
				calls  []string
				closes atomic.Int32
			)
			factory := func(_ context.Context, target string) (transport.Transport,
				error) {
				calls = append(calls, target)
				if err := setup.factoryErrs[target]; err != nil {
					return nil, err
				}
				return closeCounter{Transport: transport.NewLocal(), closes: &closes}, nil
			}
			log := newRecordLog()
			got, err := Recover(context.Background(), WithRecoveryDir(dir),
				WithRecoveryFactory(factory), WithRecoveryLogger(log.logger),
				WithRecoveryRetry(baseRetry()), WithRecoveryMasks(setup.masks...))
			if err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Recover() = %q, want %q", got, tt.want)
			}
			if lines := readLines(t, out); !slices.Equal(lines, tt.wantLines) {
				t.Errorf("post calls = %q, want %q", lines, tt.wantLines)
			}
			if !slices.Equal(calls, tt.wantFactory) {
				t.Errorf("factory calls = %q, want %q", calls, tt.wantFactory)
			}
			if want := len(tt.wantFactory) - len(setup.factoryErrs); int(closes.Load()) !=
				want {
				t.Errorf("closes = %d, want %d", closes.Load(), want)
			}
			checkRecovery(t, log, dir, tt.wantRecovered, tt.wantFailed, tt.wantError)
			for _, path := range setup.stay {
				if _, err := os.Lstat(path); err != nil {
					t.Errorf("entry %s is gone: %v", path, err)
				}
			}
			if strings.Contains(log.text(), "secret-x") {
				t.Errorf("log %s holds a secret-x value", log.text())
			}
		})
	}
}

// baseRetry returns the schedule without retries.
func baseRetry() retry.Options {
	r := fastRetry()
	r.MaxRetriesTime = -1
	return r
}

// checkRecovery reports records of the recovery other than marker recovered for the
// markers of recovered and marker recovery failed with wantError for the markers of
// failed, both paths in dir and in their order.
func checkRecovery(t *testing.T, log *recordLog, dir string, recovered, failed []string,
	wantError string) {
	t.Helper()
	var gotRecovered, gotFailed []string
	for _, r := range log.records(t, "marker recovered") {
		marker := fmt.Sprint(r["marker"])
		rel, _ := filepath.Rel(dir, marker)
		gotRecovered = append(gotRecovered, rel)
		target := strings.TrimSuffix(strings.Split(rel, "/")[0], ".json")
		if r["level"] != "WARN" || r["target"] != target ||
			r["error"] != nil {
			t.Errorf("marker recovered record %v, want warn of the target", r)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Errorf("recovered marker %s stays", marker)
		}
	}
	for _, r := range log.records(t, "marker recovery failed") {
		marker := fmt.Sprint(r["marker"])
		rel, _ := filepath.Rel(dir, marker)
		gotFailed = append(gotFailed, rel)
		if r["level"] != "ERROR" || !strings.Contains(fmt.Sprint(r["error"]), wantError) {
			t.Errorf("marker recovery failed record %v, want error with %q", r, wantError)
		}
		if _, err := os.Lstat(marker); err != nil {
			t.Errorf("failed marker %s is gone: %v", marker, err)
		}
	}
	if !slices.Equal(gotRecovered, recovered) {
		t.Errorf("recovered markers = %q, want %q", gotRecovered, recovered)
	}
	if !slices.Equal(gotFailed, failed) {
		t.Errorf("failed markers = %q, want %q", gotFailed, failed)
	}
}

func TestRecover_missingDir(t *testing.T) {
	log := newRecordLog()
	got, err := Recover(context.Background(),
		WithRecoveryDir(filepath.Join(t.TempDir(), "hooks")),
		WithRecoveryFactory(func(context.Context, string) (transport.Transport, error) {
			return nil, errors.New("unexpected call")
		}), WithRecoveryLogger(log.logger))
	if err != nil || got != nil {
		t.Errorf("Recover() = %q, %v, want nothing", got, err)
	}
	if text := log.text(); text != "" {
		t.Errorf("records %s, want none", text)
	}
}

func TestRecover_canceledWithoutMarkers(t *testing.T) {
	type args struct {
		build func(t *testing.T, dir string)
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "missing directory", args: args{build: func(*testing.T, string) {}}},
		{name: "empty directory", args: args{build: func(t *testing.T, dir string) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}}},
		{name: "subdirectories without markers", args: args{build: func(t *testing.T,
			dir string) {
			putFile(t, dir, "t1/notes.txt", "x")
			if err := os.MkdirAll(filepath.Join(dir, "t2"), 0o700); err != nil {
				t.Fatal(err)
			}
		}}},
		{name: "markers", args: args{build: func(t *testing.T, dir string) {
			putMarker(t, dir, testMarker("t1", "", []string{"unused"}))
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "hooks")
			tt.args.build(t, dir)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			got, err := Recover(ctx, WithRecoveryDir(dir),
				WithRecoveryFactory(func(context.Context, string) (transport.Transport,
					error) {
					return nil, errors.New("unexpected call")
				}))
			if err == nil || err.Error() != "marker recovery: context canceled" ||
				!errors.Is(err, context.Canceled) || got != nil {
				t.Errorf("Recover() = %q, %v, want the cancellation", got, err)
			}
		})
	}
}

func TestRecover_markerGone(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	dir := filepath.Join(t.TempDir(), "hooks")
	// The post hook removes its own marker, as another process could.
	path := markerPath(dir, "t1", "")
	post := []string{script(t, recordEnv+`
rm "$2"`), out, path}
	putMarker(t, dir, testMarker("t1", "", post))
	log := newRecordLog()
	got, err := Recover(context.Background(), WithRecoveryDir(dir),
		WithRecoveryLogger(log.logger),
		WithRecoveryFactory(func(context.Context, string) (transport.Transport, error) {
			return transport.NewLocal(), nil
		}), WithRecoveryRetry(baseRetry()))
	if err != nil || len(got) != 0 {
		t.Errorf("Recover() = %q, %v, want no failed targets", got, err)
	}
	checkRecovery(t, log, dir, []string{"t1.json"}, nil, "")
	if _, err := os.Lstat(path); err == nil {
		t.Error("marker stays")
	}
}

func TestRecover_options(t *testing.T) {
	factory := func(context.Context, string) (transport.Transport, error) {
		return transport.NewLocal(), nil
	}
	tests := []struct {
		name    string
		opts    []RecoveryOption
		wantErr string
	}{
		{name: "no directory", opts: []RecoveryOption{WithRecoveryFactory(factory), nil},
			wantErr: "marker directory is required"},
		{name: "no factory", opts: []RecoveryOption{WithRecoveryDir(t.TempDir())},
			wantErr: "transport factory is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Recover(context.Background(), tt.opts...)
			if err == nil || err.Error() != tt.wantErr || got != nil {
				t.Errorf("Recover() = %q, %v, want %q", got, err, tt.wantErr)
			}
		})
	}
}

func TestRecover_cancel(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	type args struct {
		during bool
	}
	tests := []struct {
		name      string
		args      args
		wantLines int
		want      []string
	}{
		{name: "canceled before"},
		// The marker that the cancellation interrupted stays, so its target is reported.
		{name: "canceled during post", args: args{during: true}, wantLines: 1,
			want: []string{"t1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			post := []string{script(t, recordEnv+"\nsleep 10"), out}
			dir := filepath.Join(t.TempDir(), "hooks")
			first := putMarker(t, dir, testMarker("t1", "", post))
			second := putMarker(t, dir, testMarker("t2", "", post))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.args.during {
				go func() {
					waitFor(func() bool {
						_, err := os.Stat(out)
						return err == nil
					})
					cancel()
				}()
			} else {
				cancel()
			}
			log := newRecordLog()
			got, err := Recover(ctx, WithRecoveryDir(dir), WithRecoveryLogger(log.logger),
				WithRecoveryFactory(func(context.Context, string) (transport.Transport,
					error) {
					return transport.NewLocal(), nil
				}), WithRecoveryRetry(baseRetry()))
			if !errors.Is(err, context.Canceled) || !slices.Equal(got, tt.want) {
				t.Errorf("Recover() = %q, %v, want %q and the cancellation", got, err,
					tt.want)
			}
			if lines := readLines(t, out); len(lines) != tt.wantLines {
				t.Errorf("post calls = %q, want %d", lines, tt.wantLines)
			}
			for _, path := range []string{first, second} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("marker %s is gone: %v", path, err)
				}
			}
			for _, msg := range []string{"marker recovered", "marker recovery failed"} {
				if records := log.records(t, msg); len(records) != 0 {
					t.Errorf("%s records = %v, want none", msg, records)
				}
			}
		})
	}
}

func TestRecover_cancelAfterFailure(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	type args struct {
		// viaFactory cancels in the factory of the second target; otherwise the second
		// post hook runs until the cancellation.
		viaFactory bool
	}
	tests := []struct {
		name      string
		args      args
		wantLines int
	}{
		{name: "canceled during post", args: args{}, wantLines: 2},
		{name: "canceled by the factory", args: args{viaFactory: true}, wantLines: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			post := []string{script(t, recordEnv+`
case "$2" in
fail) exit 3 ;;
sleep) sleep 10 ;;
esac`), out}
			dir := filepath.Join(t.TempDir(), "hooks")
			var paths []string
			for _, p := range []struct{ target, mode string }{{"t1", "fail"},
				{"t2", "sleep"}, {"t3", "sleep"}} {
				paths = append(paths, putMarker(t, dir, testMarker(p.target, "", append(
					slices.Clone(post), p.mode))))
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if !tt.args.viaFactory {
				go func() {
					waitFor(func() bool { return len(readLines(t, out)) >= 2 })
					cancel()
				}()
			}
			factory := func(_ context.Context, target string) (transport.Transport,
				error) {
				if tt.args.viaFactory && target == "t2" {
					cancel()
				}
				return transport.NewLocal(), nil
			}
			log := newRecordLog()
			got, err := Recover(ctx, WithRecoveryDir(dir), WithRecoveryFactory(factory),
				WithRecoveryLogger(log.logger), WithRecoveryRetry(baseRetry()))
			if !errors.Is(err, context.Canceled) ||
				err.Error() != "marker recovery: context canceled" {
				t.Errorf("Recover() error = %v, want the cancellation", err)
			}
			// The marker of t2 is interrupted and stays; t3 is not reached.
			if want := []string{"t1", "t2"}; !slices.Equal(got, want) {
				t.Errorf("Recover() = %q, want %q", got, want)
			}
			for _, path := range paths {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("marker %s is gone: %v", path, err)
				}
			}
			if lines := readLines(t, out); len(lines) != tt.wantLines {
				t.Errorf("post calls = %q, want %d", lines, tt.wantLines)
			}
			if records := log.records(t, "marker recovery failed"); len(records) != 1 ||
				records[0]["target"] != "t1" {
				t.Errorf("marker recovery failed records = %v, want one of t1", records)
			}
		})
	}
}

// cancelHandler cancels a context when it writes a record with the message msg.
type cancelHandler struct {
	slog.Handler
	msg    string
	cancel context.CancelFunc
}

// Handle implements slog.Handler.
func (h cancelHandler) Handle(ctx context.Context, r slog.Record) error {
	err := h.Handler.Handle(ctx, r)
	if r.Message == h.msg {
		h.cancel()
	}
	return err
}

// WithAttrs implements slog.Handler.
func (h cancelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

// WithGroup implements slog.Handler.
func (h cancelHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

func TestRecover_canceledUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		skipOrFail(t, "root reads a directory without permissions")
	}
	dir := filepath.Join(t.TempDir(), "hooks")
	putMarker(t, dir, testMarker("t1", "", []string{"unused"}))
	locked := filepath.Join(dir, "t2")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	factory := func(context.Context, string) (transport.Transport, error) {
		return nil, errors.New("unexpected call")
	}
	// Without the cancellation the unreadable directory is the error.
	if got, err := Recover(context.Background(), WithRecoveryDir(dir),
		WithRecoveryFactory(factory)); err == nil || got != nil ||
		errors.Is(err, context.Canceled) {
		t.Fatalf("Recover() = %q, %v, want the read error", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := Recover(ctx, WithRecoveryDir(dir), WithRecoveryFactory(factory))
	if err == nil || err.Error() != "marker recovery: context canceled" ||
		!errors.Is(err, context.Canceled) || got != nil {
		t.Errorf("Recover() = %q, %v, want the cancellation", got, err)
	}
}

func TestRecover_cancelByLogOfFailure(t *testing.T) {
	requirePrograms(t, "sh")
	type args struct {
		// markers is the number of the markers t1, t2, ..., each with a failed post.
		markers int
	}
	tests := []struct {
		name      string
		args      args
		want      []string
		wantLines int
		// wantCanceled tells that the walk stopped before the last marker.
		wantCanceled bool
	}{
		{name: "last marker", args: args{markers: 1}, want: []string{"t1"},
			wantLines: 1},
		{name: "marker before another", args: args{markers: 2}, want: []string{"t1"},
			wantLines: 1, wantCanceled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			post := []string{script(t, recordEnv+"\nexit 3"), out}
			dir := filepath.Join(t.TempDir(), "hooks")
			var paths []string
			for i := range tt.args.markers {
				paths = append(paths, putMarker(t, dir, testMarker(fmt.Sprintf("t%d", i+1),
					"", post)))
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			log := newRecordLog()
			handler := cancelHandler{Handler: log.logger.Handler(),
				msg: "marker recovery failed", cancel: cancel}
			got, err := Recover(ctx, WithRecoveryDir(dir),
				WithRecoveryLogger(slog.New(handler)), WithRecoveryRetry(baseRetry()),
				WithRecoveryFactory(func(context.Context, string) (transport.Transport,
					error) {
					return transport.NewLocal(), nil
				}))
			if !slices.Equal(got, tt.want) {
				t.Errorf("Recover() = %q, want %q", got, tt.want)
			}
			if tt.wantCanceled && (err == nil ||
				err.Error() != "marker recovery: context canceled") {
				t.Errorf("Recover() error = %v, want the cancellation", err)
			}
			if !tt.wantCanceled && err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Recover() error = %v, want nil or the cancellation", err)
			}
			if lines := readLines(t, out); len(lines) != tt.wantLines {
				t.Errorf("post calls = %q, want %d", lines, tt.wantLines)
			}
			for _, path := range paths {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("marker %s is gone: %v", path, err)
				}
			}
		})
	}
}

// killedDirEnv names the directory of the child process of TestGuard_Do_killed.
const killedDirEnv = "GUARD_KILLED_CHILD_DIR"

func TestGuard_Do_killed(t *testing.T) {
	requirePrograms(t, "sh")
	if dir := os.Getenv(killedDirEnv); dir != "" {
		runKilledChild(t, dir)
		return
	}
	dir := t.TempDir()
	// The killed child does not clean up, so its hook lives in the directory of the test.
	err := os.WriteFile(filepath.Join(dir, "hook"), []byte("#!/bin/sh\n"+markBody+"\n"),
		0o700)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestGuard_Do_killed$", "-test.count=1")
	cmd.Env = append(os.Environ(), killedDirEnv+"="+dir)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := waitFor(func() bool {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		return err == nil
	})
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if !ready {
		t.Fatalf("child is not in the work in 5 s, output:\n%s", output.String())
	}
	journal := filepath.Join(dir, "journal")
	if got := readLines(t, journal); !slices.Equal(got, []string{PhasePre}) {
		t.Fatalf("phases of the killed child = %v, want pre", got)
	}
	hooks := filepath.Join(dir, "hooks")
	got, err := Recover(context.Background(), WithRecoveryDir(hooks),
		WithRecoveryFactory(func(context.Context, string) (transport.Transport, error) {
			return transport.NewLocal(), nil
		}), WithRecoveryRetry(baseRetry()))
	if err != nil || got != nil {
		t.Errorf("Recover() = %q, %v, want nothing", got, err)
	}
	if got := readLines(t, journal); !slices.Equal(got,
		[]string{PhasePre, PhaseRecovery}) {
		t.Errorf("phases = %v, want pre and recovery", got)
	}
	if names := dirNames(t, hooks); len(names) != 0 {
		t.Errorf("marker directory holds %q after the recovery, want nothing", names)
	}
}

// runKilledChild runs a guard with the markers in dir whose work waits to be killed
// after it creates the file ready.
func runKilledChild(t *testing.T, dir string) {
	journal := filepath.Join(dir, "journal")
	hook := Hook{Command: []string{filepath.Join(dir, "hook"), journal}, RunOn: RunOnLocal}
	g, err := NewGuard(append(baseOptions(newRecordLog()), WithPre(hook), WithPost(hook),
		WithMarkerDir(filepath.Join(dir, "hooks")))...)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Do(context.Background(), func(context.Context,
		func(context.Context) error) error {
		if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600); err != nil {
			return err
		}
		time.Sleep(time.Minute)
		return errors.New("child is not killed in a minute")
	})
	t.Fatalf("Do() returned %v in the child", err)
}
