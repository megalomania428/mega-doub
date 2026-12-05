// cspell:ignore doub

package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// readTestMarker returns the content of the marker at path.
func readTestMarker(t *testing.T, path string) markerData {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data markerData
	if err := json.Unmarshal(content, &data); err != nil {
		t.Fatalf("marker %s: %v", path, err)
	}
	return data
}

// checkMode reports a file at path whose permissions are not mode.
func checkMode(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Error(err)
		return
	}
	if got := info.Mode().Perm(); got != mode {
		t.Errorf("mode of %s = %v, want %v", path, got, mode)
	}
}

// dirNames returns the names in the directory dir, none for a missing one.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestGuard_Do_marker(t *testing.T) {
	requirePrograms(t, "sh")
	// The pre hook fails with the code 9 when the marker is missing.
	const preBody = `test -f "$2" || exit 9
echo '::mega-doub::set A=1'
echo '::mega-doub::mask hidden-1'`
	type args struct {
		source    string
		preBody   string
		postBody  string
		renewBody string
		noPost    bool
		existing  bool
	}
	tests := []struct {
		name       string
		args       args
		wantPhases []string
		wantWork   bool
		wantSkip   bool
		wantErr    string
		wantMarker bool
		// wantMasks are in the marker that stays after Do.
		wantMasks []string
	}{
		{name: "target", args: args{preBody: preBody}, wantWork: true,
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "source", args: args{source: "src", preBody: preBody}, wantWork: true,
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "renew rewrites the marker", args: args{preBody: preBody,
			renewBody: "echo '::mega-doub::set B=2'\necho '::mega-doub::mask hidden-2'"},
			wantWork: true},
		{name: "failed post leaves the marker", args: args{preBody: preBody,
			postBody: "exit 4"}, wantWork: true, wantErr: "post hook: ",
			wantMarker: true, wantMasks: []string{"hidden-1"},
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "failed pre", args: args{preBody: preBody + "\nexit 3"},
			wantErr: "pre hook: ", wantPhases: []string{PhasePre, PhasePost}},
		{name: "failed pre and post keep the mask", args: args{
			preBody: preBody + "\nexit 3", postBody: "exit 4"}, wantErr: "pre hook: ",
			wantMarker: true, wantMasks: []string{"hidden-1"},
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "skip", args: args{preBody: preBody + "\necho '::mega-doub::skip off'"},
			wantSkip: true, wantPhases: []string{PhasePre, PhasePost}},
		{name: "existing marker", args: args{preBody: preBody, existing: true},
			wantErr: "post of a previous run is not recovered", wantMarker: true},
		{name: "no marker without post", args: args{preBody: "", noPost: true},
			wantWork: true, wantPhases: []string{PhasePre}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			dir := filepath.Join(t.TempDir(), "hooks")
			scope := testScope
			scope.Source = tt.args.source
			path := markerPath(dir, scope.Target, scope.Source)
			local := func(body string) Hook {
				return Hook{Command: []string{script(t, markBody+"\n"+body), out, path},
					RunOn: RunOnLocal}
			}
			post := local(tt.args.postBody)
			opts := []Option{WithScope(scope), WithMarkerDir(dir),
				WithPre(local(tt.args.preBody))}
			if !tt.args.noPost {
				opts = append(opts, WithPost(post))
			}
			if tt.args.renewBody != "" {
				renew := local(tt.args.renewBody)
				renew.Every, renew.Timeout = renewInterval, renewTimeout
				opts = append(opts, WithRenew(renew))
			}
			if tt.args.existing {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			g, err := NewGuard(append(baseOptions(newRecordLog()), opts...)...)
			if err != nil {
				t.Fatal(err)
			}
			worked := false
			err = g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				worked = true
				if tt.args.noPost {
					if names := dirNames(t, dir); len(names) != 0 {
						t.Errorf("marker directory holds %q, want nothing", names)
					}
					return nil
				}
				if tt.args.renewBody != "" && !waitFor(func() bool {
					return readTestMarker(t, path).Vars["B"] == "2"
				}) {
					t.Error("renew did not rewrite the marker in 5 s")
				}
				checkMarker(t, dir, path, scope, post)
				return nil
			})
			var skip *source.SkipError
			switch {
			case tt.wantSkip:
				if !errors.As(err, &skip) {
					t.Errorf("Do() error = %v, want a skip", err)
				}
			case tt.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Do() error = %v, want %q in it", err, tt.wantErr)
				}
			case err != nil:
				t.Errorf("Do() error = %v, want nil", err)
			}
			if worked != tt.wantWork {
				t.Errorf("work called = %v, want %v", worked, tt.wantWork)
			}
			got := readLines(t, out)
			if tt.args.renewBody != "" {
				checkRenewPhases(t, got, 1)
			} else if !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
			_, statErr := os.Stat(path)
			if exists := statErr == nil; exists != tt.wantMarker {
				t.Errorf("marker exists after Do = %v (%v), want %v", exists, statErr,
					tt.wantMarker)
			}
			if len(tt.wantMasks) > 0 {
				data := readTestMarker(t, path)
				for _, m := range tt.wantMasks {
					if !slices.Contains(data.Masks, m) {
						t.Errorf("marker masks = %q, want %q in them", data.Masks, m)
					}
				}
			}
			if tt.args.existing {
				if content, err := os.ReadFile(path); err != nil || string(content) != "old" {
					t.Errorf("existing marker = %q, %v, want old", content, err)
				}
				want := "marker " + path + ": post of a previous run is not recovered"
				if err == nil || err.Error() != want {
					t.Errorf("Do() error = %v, want %q", err, want)
				}
			}
		})
	}
}

// checkMarker reports a marker at path in dir that does not hold the scope, the post
// hook, the variable A and the mask of the pre hook, or that has wrong permissions or
// a temporary file beside it.
func checkMarker(t *testing.T, dir, path string, scope Scope, post Hook) {
	t.Helper()
	data := readTestMarker(t, path)
	if data.Version != 1 || data.Instance != scope.Instance || data.RunID != scope.RunID ||
		data.Target != scope.Target || data.Source != scope.Source {
		t.Errorf("marker %+v, want version 1 of the scope %+v", data, scope)
	}
	if data.Started.IsZero() || data.Started.Location() != time.UTC ||
		time.Since(data.Started) > time.Minute {
		t.Errorf("started = %v, want a recent UTC time", data.Started)
	}
	wantPost := markerHook{Command: post.Command, Timeout: "1m0s", RunOn: RunOnLocal,
		Env: []string{}}
	if !slices.Equal(data.Post.Command, wantPost.Command) ||
		data.Post.Timeout != wantPost.Timeout || data.Post.RunOn != wantPost.RunOn ||
		data.Post.Retries != 0 || data.Post.Sudo || data.Post.Env == nil ||
		!slices.Equal(data.Post.Env, wantPost.Env) {
		t.Errorf("post = %+v, want %+v", data.Post, wantPost)
	}
	if data.Vars["A"] != "1" || !slices.Contains(data.Masks, "hidden-1") ||
		data.TargetVars == nil {
		t.Errorf("marker vars %v, masks %q, target vars %v, want A=1 and hidden-1",
			data.Vars, data.Masks, data.TargetVars)
	}
	checkMode(t, path, 0o600)
	checkMode(t, dir, 0o700)
	if scope.Source != "" {
		checkMode(t, filepath.Dir(path), 0o700)
	}
	if names := dirNames(t, filepath.Dir(path)); !slices.Equal(names,
		[]string{filepath.Base(path)}) {
		t.Errorf("directory of the marker holds %q, want only the marker", names)
	}
}

func TestGuard_Do_markerGone(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	dir := filepath.Join(t.TempDir(), "hooks")
	path := markerPath(dir, testScope.Target, "")
	// The post hook removes the marker itself, as another process could.
	post := Hook{Command: []string{script(t, markBody+"\nrm \"$2\""), out, path},
		RunOn: RunOnLocal}
	g, err := NewGuard(append(baseOptions(newRecordLog()), WithMarkerDir(dir),
		WithPre(phaseFile(out).hook(t, "")), WithPost(post))...)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Do(context.Background(), func(context.Context,
		func(context.Context) error) error {
		return nil
	})
	if err != nil {
		t.Errorf("Do() error = %v, want nil", err)
	}
	if _, err := os.Lstat(path); err == nil {
		t.Error("marker stays")
	}
	if got := readLines(t, out); !slices.Equal(got, []string{PhasePre, PhasePost}) {
		t.Errorf("phases = %v, want pre and post", got)
	}
}

func TestGuard_Do_markerFailedRenew(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	dir := filepath.Join(t.TempDir(), "hooks")
	path := markerPath(dir, testScope.Target, "")
	renew := phaseFile(out).hook(t, "echo '::mega-doub::mask hidden-2'\nexit 5")
	renew.Every, renew.Timeout = renewInterval, renewTimeout
	g, err := NewGuard(append(baseOptions(newRecordLog()), WithMarkerDir(dir),
		WithPre(phaseFile(out).hook(t, "")), WithRenew(renew),
		WithPost(phaseFile(out).hook(t, "exit 4")))...)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Do(context.Background(), func(ctx context.Context,
		_ func(context.Context) error) error {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Error("work is not canceled in 5 s")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "exit code 5") ||
		!strings.Contains(err.Error(), "exit code 4") {
		t.Errorf("Do() error = %v, want the failures of renew and post", err)
	}
	// Recovery repeats post with the mask of the failed renew call.
	if data := readTestMarker(t, path); !slices.Contains(data.Masks, "hidden-2") {
		t.Errorf("marker masks = %q, want hidden-2 in them", data.Masks)
	}
}

func TestGuard_Do_markerRewriteFails(t *testing.T) {
	requirePrograms(t, "sh")
	if os.Geteuid() == 0 {
		t.Skip("root writes to a directory without the write permission")
	}
	out := outFile(t)
	dir := filepath.Join(t.TempDir(), "hooks")
	path := markerPath(dir, testScope.Target, "")
	renew := phaseFile(out).hook(t, "echo '::mega-doub::set B=2'")
	renew.Every, renew.Timeout = renewInterval, renewTimeout
	log := newRecordLog()
	g, err := NewGuard(append(baseOptions(log), WithMarkerDir(dir),
		WithPre(phaseFile(out).hook(t, "")), WithRenew(renew),
		WithPost(phaseFile(out).hook(t, "")))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})
	err = g.Do(context.Background(), func(ctx context.Context,
		_ func(context.Context) error) error {
		if err := os.Chmod(dir, 0o500); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Error("work is not canceled in 5 s")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "marker: ") {
		t.Errorf("Do() error = %v, want the failure of the marker", err)
	}
	records := log.records(t, "lease renewal failed")
	if len(records) != 1 || !strings.Contains(records[0]["error"].(string), "marker: ") {
		t.Errorf("lease renewal failed records = %v, want one of the marker", records)
	}
	if got := readLines(t, out); !slices.Equal(got,
		[]string{PhasePre, PhaseRenew, PhasePost}) {
		t.Errorf("phases = %v, want pre, renew and post", got)
	}
	// The directory without the write permission keeps the marker after post too.
	if data := readTestMarker(t, path); data.Vars["B"] != "" {
		t.Errorf("marker vars = %v, want no B", data.Vars)
	}
}

func TestGuard_Do_markerNotUTF8(t *testing.T) {
	requirePrograms(t, "sh")
	const bad = "\xff\xfe"
	type args struct {
		preBody    string
		targetVars map[string]string
		masks      []string
	}
	tests := []struct {
		name string
		args args
		// wantPhases are the hooks that ran; a marker that fails to publish stops Do
		// before pre.
		wantPhases []string
		wantWork   bool
	}{
		{name: "set value", args: args{preBody: `printf '::mega-doub::set A=\377\376\n'`},
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "mask", args: args{preBody: `printf '::mega-doub::mask x\377\376\n'`},
			wantPhases: []string{PhasePre, PhasePost}},
		{name: "mask and set", args: args{preBody: `echo '::mega-doub::set A=1'
printf '::mega-doub::mask \377\n'`}, wantPhases: []string{PhasePre, PhasePost}},
		{name: "target variable", args: args{targetVars: map[string]string{"T": bad}}},
		{name: "target mask", args: args{masks: []string{bad}}},
		{name: "valid text", args: args{preBody: `printf '::mega-doub::set A=\303\251\n'`},
			wantWork: true, wantPhases: []string{PhasePre, PhasePost}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			dir := filepath.Join(t.TempDir(), "hooks")
			path := markerPath(dir, testScope.Target, "")
			log := newRecordLog()
			g, err := NewGuard(append(baseOptions(log), WithMarkerDir(dir),
				WithTargetVars(tt.args.targetVars), WithTargetMasks(tt.args.masks...),
				WithPre(phaseFile(out).hook(t, tt.args.preBody)),
				WithPost(phaseFile(out).hook(t, "")))...)
			if err != nil {
				t.Fatal(err)
			}
			worked := false
			err = g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				worked = true
				return nil
			})
			if tt.wantWork {
				if err != nil {
					t.Errorf("Do() error = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "marker: ") ||
				!strings.Contains(err.Error(), "UTF-8") {
				t.Errorf("Do() error = %v, want the failure of the marker", err)
			}
			if worked != tt.wantWork {
				t.Errorf("work called = %v, want %v", worked, tt.wantWork)
			}
			if got := readLines(t, out); !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
			// The marker neither holds the replacement character nor the value.
			if content, err := os.ReadFile(path); err == nil &&
				strings.Contains(string(content), "\ufffd") {
				t.Errorf("marker %q holds U+FFFD", content)
			}
			for _, text := range []string{fmt.Sprint(err), log.text()} {
				for _, value := range []string{"\xff", "\ufffd", "ufffd", "\\xff", "\\377"} {
					if strings.Contains(text, value) {
						t.Errorf("%q holds the value %q", text, value)
					}
				}
			}
		})
	}
}

func TestGuard_Do_markerTargetDirLink(t *testing.T) {
	requirePrograms(t, "sh")
	type args struct {
		// build prepares the directory of the markers dir for the target.
		build func(t *testing.T, dir string)
	}
	tests := []struct {
		name       string
		args       args
		wantErr    bool
		wantPhases []string
	}{
		{name: "link to a directory", args: args{build: func(t *testing.T, dir string) {
			if err := os.Symlink(t.TempDir(), filepath.Join(dir, testScope.Target)); err != nil {
				t.Fatal(err)
			}
		}}, wantErr: true},
		{name: "link to nothing", args: args{build: func(t *testing.T, dir string) {
			link := filepath.Join(dir, testScope.Target)
			if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), link); err != nil {
				t.Fatal(err)
			}
		}}, wantErr: true},
		{name: "file", args: args{build: func(t *testing.T, dir string) {
			putFile(t, dir, testScope.Target, "x")
		}}, wantErr: true},
		{name: "real directory", args: args{build: func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, testScope.Target), 0o700); err != nil {
				t.Fatal(err)
			}
		}}, wantPhases: []string{PhasePre, PhasePost}},
		{name: "no directory", args: args{build: func(*testing.T, string) {}},
			wantPhases: []string{PhasePre, PhasePost}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			dir := filepath.Join(t.TempDir(), "hooks")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			tt.args.build(t, dir)
			scope := testScope
			scope.Source = "src"
			g, err := NewGuard(append(baseOptions(newRecordLog()), WithScope(scope),
				WithMarkerDir(dir), WithPre(phaseFile(out).hook(t, "")),
				WithPost(phaseFile(out).hook(t, "")))...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				return nil
			})
			if tt.wantErr != (err != nil) {
				t.Errorf("Do() error = %v, want an error = %v", err, tt.wantErr)
			}
			if got := readLines(t, out); !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
		})
	}
}

func TestGuard_Do_markerDirIsLink(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	volume := filepath.Join(t.TempDir(), "volume")
	if err := os.Mkdir(volume, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "hooks")
	if err := os.Symlink(volume, dir); err != nil {
		t.Fatal(err)
	}
	scope := testScope
	scope.Source = "src"
	g, err := NewGuard(append(baseOptions(newRecordLog()), WithScope(scope),
		WithMarkerDir(dir), WithPre(phaseFile(out).hook(t, "")),
		WithPost(phaseFile(out).hook(t, "")))...)
	if err != nil {
		t.Fatal(err)
	}
	err = g.Do(context.Background(), func(context.Context,
		func(context.Context) error) error {
		return nil
	})
	if err != nil {
		t.Errorf("Do() error = %v, want nil: the directory of the markers may be a link",
			err)
	}
	if got := readLines(t, out); !slices.Equal(got, []string{PhasePre, PhasePost}) {
		t.Errorf("phases = %v, want pre and post", got)
	}
}

func TestGuard_Do_markerNotUTF8Renew(t *testing.T) {
	type args struct {
		line string
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "set value", args: args{line: "::mega-doub::set A=\xff\xfe\n"}},
		{name: "mask", args: args{line: "::mega-doub::mask x\xff\xfe\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Calls: 0 is pre, 1 is the first renew, then post.
			stub := &captureStub{kind: transport.KindLocal,
				output: map[int]string{1: tt.args.line}}
			dir := filepath.Join(t.TempDir(), "hooks")
			log := newRecordLog()
			hook := Hook{Command: []string{"stub"}}
			renew := Hook{Command: []string{"stub"}, Every: renewInterval,
				Timeout: renewTimeout}
			g, err := NewGuard(append(baseOptions(log), WithMarkerDir(dir),
				WithTargetTransport(stub), WithPre(hook), WithRenew(renew),
				WithPost(hook))...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(ctx context.Context,
				_ func(context.Context) error) error {
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
					return errors.New("work is not canceled in 5 s")
				}
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "marker: ") ||
				!strings.Contains(err.Error(), "UTF-8") {
				t.Errorf("Do() error = %v, want the failure of the marker", err)
			}
			records := log.records(t, "lease renewal failed")
			if len(records) != 1 || records[0]["level"] != "ERROR" {
				t.Errorf("lease renewal failed records = %v, want one error", records)
			}
			if names := dirNames(t, dir); len(names) != 0 {
				t.Errorf("marker directory holds %q after post, want nothing", names)
			}
			for _, text := range []string{fmt.Sprint(err), log.text()} {
				for _, value := range []string{"\xff", "\ufffd", "ufffd", "\\xff", "\\377"} {
					if strings.Contains(text, value) {
						t.Errorf("%q holds the value %q", text, value)
					}
				}
			}
		})
	}
}
