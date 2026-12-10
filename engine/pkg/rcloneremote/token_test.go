// cspell:ignore rcloneremote

package rcloneremote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rclone/rclone/fs/config"
)

// writeTokenFile writes the token file at path with the fingerprint of the secret and
// the token.
func writeTokenFile(t *testing.T, path, secret, tok string) {
	t.Helper()
	data, err := json.Marshal(tokenData{Fingerprint: fingerprint(secret), Token: tok})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func Test_fingerprint(t *testing.T) {
	const want = "b8da4733a1fea003ff7b570d174a917348fd5a3b17c6253cdec4141c1c172cbd"
	if got := fingerprint("fake-secret-1"); got != want {
		t.Errorf("fingerprint() = %q, want %q", got, want)
	}
}

// matrixPaths lists the states of the path at New and the changes of the path before
// SaveToken. "same" keeps the path; "gone" for an absent path and "link" for a link are
// left out as duplicates.
var (
	fileChanges = []string{
		"same", "gone", "link", "directory", "blocked", "other", "foreign", "unreadable",
	}
	matrixPaths = []struct {
		initial string
		later   []string
	}{
		{"none", []string{"same", "link", "directory", "blocked", "other", "foreign",
			"unreadable"}},
		{"match", fileChanges},
		{"foreign", fileChanges},
		{"invalid", fileChanges},
		{"bad fingerprint", []string{"same"}},
		{"no token", []string{"same"}},
		{"unreadable", []string{"same", "gone", "link", "other"}},
		{"link", []string{"same", "gone", "blocked"}},
		{"directory", []string{"same", "gone"}},
		{"blocked", []string{"same", "gone"}},
	}
)

// matrixCase is a case of TestRemote_SaveToken: the path at New, a write before the
// change, the change of the path and the token of the section: "same" as the next run's,
// "other" or "empty".
type matrixCase struct {
	initial, later, token string
	written               bool
}

func (c matrixCase) name() string {
	phase := "before the write"
	if c.written {
		phase = "after the write"
	}
	return fmt.Sprintf("%s, %s, path %s, token %s", phase, c.initial, c.later, c.token)
}

// matrixWant is the outcome of a case: the result and the error of SaveToken, the file at
// the end ("kept", "removed" or "token" with the "written" or "other" token) and the
// kinds of the warnings.
type matrixWant struct {
	saved    bool
	err      string
	file     string
	token    string
	warnings []string
}

const (
	errNotRegular  = "rclone token file is not a regular file"
	errNotChecked  = "rclone token file cannot be checked"
	warnInvalid    = "is invalid"
	warnNotChecked = "cannot be checked"
	warnNotRead    = "cannot be read"
)

// pathAtSave returns what SaveToken finds at the token file path: "absent", "regular",
// "unreadable", "link", "directory" or "blocked".
func (c matrixCase) pathAtSave() string {
	switch {
	case c.later == "gone":
		return "absent"
	case c.later == "other" || c.later == "foreign":
		return "regular"
	case c.later != "same":
		return c.later
	case c.written:
		return "regular"
	case c.initial == "none":
		return "absent"
	case slices.Contains([]string{"link", "directory", "blocked", "unreadable"}, c.initial):
		return c.initial
	}
	return "regular"
}

// want applies the behavior of SaveToken to the case. The token of the next run is the
// one of the file of this Remote (the written one, else the matching one), else the
// secret.
func (c matrixCase) want() matrixWant {
	at := c.pathAtSave()
	stale := !c.written && slices.Contains([]string{"foreign", "invalid", "bad fingerprint",
		"no token"}, c.initial)
	own := c.written || c.initial == "match"
	ownBroken := own && slices.Contains([]string{"link", "directory", "blocked"}, at)
	w := matrixWant{file: "kept"}
	recheck := false
	switch {
	case c.token == "same" && !ownBroken:
		recheck = stale
		if own && at == "absent" {
			w.saved, w.file, w.token = true, "token", "saved"
			if c.written {
				w.token = "written"
			}
		} else if stale && (c.later == "same" || c.later == "foreign") {
			w.file = "removed"
		}
	case at == "link" || at == "directory":
		w.err = errNotRegular
	case at == "blocked":
		w.err = errNotChecked
	case c.token == "other":
		w.saved, w.file, w.token = true, "token", "other"
	default:
		recheck = own && (at == "regular" || at == "unreadable")
		if own && c.later == "same" {
			w.file = "removed"
		}
	}
	kinds := map[string]bool{}
	switch c.initial {
	case "invalid", "bad fingerprint", "no token", "link", "directory":
		kinds[warnInvalid] = true
	case "unreadable":
		kinds[warnNotRead] = true
	case "blocked":
		kinds[warnNotChecked] = true
	}
	switch {
	case at == "link" || at == "directory":
		kinds[warnInvalid] = true
	case at == "blocked":
		kinds[warnNotChecked] = true
	case at == "unreadable" && recheck:
		kinds[warnNotRead] = true
	}
	w.warnings = slices.Sorted(maps.Keys(kinds))
	return w
}

// makeLink puts a symbolic link at path to a token file in dir.
func makeLink(t *testing.T, dir, path, secret string) {
	t.Helper()
	target := filepath.Join(dir, "fake-target")
	writeTokenFile(t, target, secret, "fake-target-1")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// skipRoot skips the test for a user who reads files without the permission.
func skipRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads files without the permission")
	}
}

// setupPath prepares the token file path in dir as the state says; "same" does nothing.
// The states of the files of the secret hold the token fake-saved-1, the changed ones
// fake-saved-2.
func setupPath(t *testing.T, state, dir, path, secret string) {
	t.Helper()
	if state == "same" || state == "none" {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if state == "blocked" {
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	switch state {
	case "match":
		writeTokenFile(t, path, secret, "fake-saved-1")
	case "foreign":
		writeTokenFile(t, path, "fake-old-secret", "fake-saved-1")
	case "invalid":
		if err := os.WriteFile(path, []byte("{fake"), 0o600); err != nil {
			t.Fatal(err)
		}
	case "bad fingerprint":
		data := `{"fingerprint":"fake","token":"fake-saved-1"}`
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	case "no token":
		writeTokenFile(t, path, secret, "")
	case "other":
		writeTokenFile(t, path, secret, "fake-saved-2")
	case "unreadable":
		skipRoot(t)
		writeTokenFile(t, path, secret, "fake-saved-1")
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
	case "link":
		makeLink(t, dir, path, secret)
	case "directory":
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	case "gone":
	default:
		t.Fatalf("unknown state %q", state)
	}
}

// pathSnapshot is what is at a token file path: the kind, the mode, the content and the
// target of a link.
type pathSnapshot struct {
	kind string
	mode os.FileMode
	data string
	link string
}

// snapshot reads what is at path, the content of a file without the permission to read
// it included. A path below a file, which Lstat cannot check, is the file.
func snapshot(t *testing.T, path string) pathSnapshot {
	t.Helper()
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return pathSnapshot{kind: "absent"}
	case err != nil:
		data, err := os.ReadFile(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		return pathSnapshot{kind: "blocked", data: string(data)}
	case info.IsDir():
		return pathSnapshot{kind: "directory", mode: info.Mode()}
	}
	snap := pathSnapshot{kind: "regular", mode: info.Mode()}
	if info.Mode()&os.ModeSymlink != 0 {
		snap.kind = "link"
		if snap.link, err = os.Readlink(path); err != nil {
			t.Fatal(err)
		}
	} else if info.Mode().Perm() == 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
		}()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	snap.data = string(data)
	return snap
}

// openMatrix prepares the token file path as the state says, makes the Remote with the
// secret token, opens it and returns it with the section, the directory and the path.
func openMatrix(t *testing.T, initial, secret string) (*Remote, string, string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "rclone", "fake-target")
	path := filepath.Join(dir, "fake-source.token.json")
	setupPath(t, initial, dir, path, secret)
	r, err := New("memory", WithSecrets(map[string]string{"token": secret}),
		WithTokenFile(path))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	s := openSession(t)
	if _, err := r.Open(s.Context(), s.Name(), memoryRoot(t)); err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	return r, s.Name(), dir, path
}

func TestRemote_SaveToken(t *testing.T) {
	var cases []matrixCase
	for _, p := range matrixPaths {
		writable := !slices.Contains([]string{"link", "directory", "blocked"}, p.initial)
		for _, later := range p.later {
			for _, token := range []string{"same", "other", "empty"} {
				cases = append(cases, matrixCase{p.initial, later, token, false})
				if writable {
					cases = append(cases, matrixCase{p.initial, later, token, true})
				}
			}
		}
	}
	for _, c := range cases {
		t.Run(c.name(), func(t *testing.T) {
			secret := tokenJSON(t, "fake-access-1")
			r, section, dir, path := openMatrix(t, c.initial, secret)
			chosen := secret
			if c.initial == "match" {
				chosen = "fake-saved-1"
				checkMasks(t, r.Masks(), chosen, secret)
			}
			if got, _ := config.FileGetValue(section, "token"); got != chosen {
				t.Errorf("token of the section = %q, want %q", got, chosen)
			}
			if c.written {
				putToken(t, section, "fake-access-2")
				if saved, err := r.SaveToken(); !saved || err != nil {
					t.Fatalf("first SaveToken() = %v, %v, want true, nil", saved, err)
				}
			}
			setupPath(t, c.later, dir, path, secret)
			switch c.token {
			case "other":
				putToken(t, section, "fake-access-3")
			case "empty":
				config.FileSetValue(section, "token", "")
			}
			before := snapshot(t, path)
			if err := r.Close(context.Background()); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			want := c.want()
			for i := range 2 {
				saved, err := r.SaveToken()
				wantSaved := want.saved && i == 0
				if saved != wantSaved || (err == nil) != (want.err == "") ||
					err != nil && err.Error() != want.err {
					t.Errorf("SaveToken() call %d = %v, %v, want %v, %q", i+1, saved, err,
						wantSaved, want.err)
				}
			}
			checkWarnings(t, r.Warnings(), want.warnings)
			switch want.file {
			case "kept":
				if after := snapshot(t, path); after != before {
					t.Errorf("path = %+v, want it kept as %+v", after, before)
				}
			case "removed":
				if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Lstat(%s) error = %v, want no file", path, err)
				}
			default:
				token := map[string]string{"written": tokenJSON(t, "fake-access-2"),
					"other": tokenJSON(t, "fake-access-3"), "saved": "fake-saved-1"}[want.token]
				checkFile(t, path, secret, token, false)
			}
		})
	}
}

// checkWarnings checks that the warnings are one for each of the kinds, no more.
func checkWarnings(t *testing.T, warnings, kinds []string) {
	t.Helper()
	if len(warnings) != len(kinds) {
		t.Errorf("Warnings() = %q, want one for each of %q", warnings, kinds)
		return
	}
	for _, kind := range kinds {
		if n := len(slices.DeleteFunc(slices.Clone(warnings), func(w string) bool {
			return !strings.Contains(w, kind)
		})); n != 1 {
			t.Errorf("Warnings() = %q, want one with %q", warnings, kind)
		}
	}
}

func TestRemote_SaveToken_emptySecretKeepsFile(t *testing.T) {
	for _, initial := range []string{"foreign", "invalid"} {
		t.Run(initial, func(t *testing.T) {
			r, _, _, path := openMatrix(t, initial, "")
			before := snapshot(t, path)
			if err := r.Close(context.Background()); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			if saved, err := r.SaveToken(); saved || err != nil {
				t.Errorf("SaveToken() = %v, %v, want false, nil", saved, err)
			}
			if after := snapshot(t, path); after != before {
				t.Errorf("path = %+v, want it kept as %+v", after, before)
			}
		})
	}
}

func TestRemote_reread_changedPath(t *testing.T) {
	const format = "rclone token file %s %s, the token from secrets is used"
	for _, initial := range []string{"match", "foreign"} {
		for _, c := range []struct{ later, problem string }{
			{"link", "is invalid"},
			{"directory", "is invalid"},
			{"invalid", "is invalid"},
			{"unreadable", "cannot be read"},
		} {
			t.Run(initial+" to "+c.later, func(t *testing.T) {
				r, _, dir, path := openMatrix(t, initial, "fake-secret-1")
				if got := r.Warnings(); len(got) != 0 {
					t.Fatalf("Warnings() = %q, want none", got)
				}
				setupPath(t, c.later, dir, path, "fake-secret-1")
				want := []string{fmt.Sprintf(format, path, c.problem)}
				for range 2 {
					r.reread()
					if got := r.Warnings(); !slices.Equal(got, want) {
						t.Errorf("Warnings() = %q, want %q", got, want)
					}
				}
			})
		}
	}
}

func TestRemote_SaveToken_removeFails(t *testing.T) {
	skipRoot(t)
	for _, c := range []struct{ name, initial, token string }{
		{"stale file, token same", "foreign", "same"},
		{"file of the Remote, token empty", "match", "empty"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, section, dir, path := openMatrix(t, c.initial, tokenJSON(t, "fake-access-1"))
			if c.token == "empty" {
				config.FileSetValue(section, "token", "")
			}
			before := snapshot(t, path)
			if err := r.Close(context.Background()); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			if saved, err := r.SaveToken(); saved || err == nil {
				t.Errorf("SaveToken() = %v, %v, want false and an error", saved, err)
			}
			if after := snapshot(t, path); after != before {
				t.Errorf("path = %+v, want it kept as %+v", after, before)
			}
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if saved, err := r.SaveToken(); saved || err != nil {
				t.Errorf("second SaveToken() = %v, %v, want false, nil", saved, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Lstat(%s) error = %v, want no file", path, err)
			}
		})
	}
}

func TestRemote_SaveToken_withoutSecretToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rclone", "fake-target", "fake-source.token.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTokenFile(t, path, "fake-secret-1", "fake-saved-1")
	r, err := New("memory", WithTokenFile(path))
	if err != nil {
		t.Fatal(err)
	}
	s := openSession(t)
	if _, err := r.Open(s.Context(), s.Name(), memoryRoot(t)); err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	putToken(t, s.Name(), "fake-access-2")
	if err := r.Close(context.Background()); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if saved, err := r.SaveToken(); saved || err != nil {
		t.Errorf("SaveToken() = %v, %v, want false, nil", saved, err)
	}
	checkFile(t, path, "fake-secret-1", "fake-saved-1", false)
}

// checkFile checks the token file at path: the modes, the fingerprint and the token. An
// empty token means no file, kept means a path that is not a token file.
func checkFile(t *testing.T, path, secret, tok string, kept bool) {
	t.Helper()
	info, err := os.Lstat(path)
	if kept {
		if err != nil || info.Mode().IsRegular() {
			t.Errorf("Lstat(%s) = %v, %v, want the path kept", path, info, err)
		}
		return
	}
	if tok == "" {
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(%s) error = %v, want no file", path, err)
		}
		return
	}
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("Lstat(%s) = %v, %v, want a file with the mode 0600", path, info, err)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("directory of the file = %v, %v, want the mode 0700", dirInfo, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var content tokenData
	if err := json.Unmarshal(data, &content); err != nil {
		t.Fatal(err)
	}
	if content != (tokenData{Fingerprint: fingerprint(secret), Token: tok}) {
		t.Errorf("token file = %+v, want the token %q", content, tok)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if names := entryNames(entries); !slices.Equal(names, []string{filepath.Base(path)}) {
		t.Errorf("directory of the file has %q, want only the file", names)
	}
}

// entryNames returns the names of the entries of a directory.
func entryNames(entries []os.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestRemote_SaveToken_beforeClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rclone", "fake-target", "fake-source.token.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTokenFile(t, path, "fake-old-secret", "fake-saved-1")
	secret := tokenJSON(t, "fake-access-1")
	r, err := New("memory", WithSecrets(map[string]string{"token": secret}),
		WithTokenFile(path))
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := r.SaveToken(); saved || err != nil {
		t.Errorf("SaveToken() without Open = %v, %v, want false, nil", saved, err)
	}
	checkFile(t, path, "fake-old-secret", "fake-saved-1", false)
	s := openSession(t)
	if _, err := r.Open(s.Context(), s.Name(), memoryRoot(t)); err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	putToken(t, s.Name(), "fake-access-2")
	if saved, err := r.SaveToken(); !saved || err != nil {
		t.Errorf("SaveToken() before Close = %v, %v, want true, nil", saved, err)
	}
	written, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(context.Background()); err != nil {
		t.Errorf("Close() error = %v", err)
	}
	checkNotRewritten(t, r, path, written)
	checkFile(t, path, secret, tokenJSON(t, "fake-access-2"), false)
}
