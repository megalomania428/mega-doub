//go:build integration

// Package integration is documented in manifest.go.
package integration

// cspell:ignore doub duplicacy

import (
	"crypto/rand"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// localPassword is the storage password of the tests of the commands.
const localPassword = "fake-it-commands-password"

// localRandom is the incompressible file of the tree of the tests of the commands, in
// the directory of the source data of the target local; dataChunkMin is the size above
// which a chunk file of their storage holds its data: the metadata chunks are far
// smaller.
const (
	localRandom     = "local/data/random.bin"
	localRandomSize = 256 << 10
	dataChunkMin    = localRandomSize / 2
)

// localFiles are the text files of the tree of the tests of the commands: their paths
// under the copy directory and their content. No file is empty: verify fails an empty
// file outside the sources.
var localFiles = map[string]string{
	"top.txt":              "top\n",
	"docs/a.txt":           "alpha\n",
	"docs/b.md":            "# beta\n",
	"local/data/notes.txt": "notes\n",
}

// localTargets declares the sources whose directories the tree of the tests of verify
// holds: verify takes the layouts of the artifacts from them, the sources never run.
const localTargets = "targets:\n  - name: local\n    transport: local\n    sources:\n" +
	"      - {type: files, id: data, paths: ['/srv/data']}\n" +
	"      - {type: pg_dump, id: databases}\n"

// localEnv is a storage in a local directory and the configuration of mega-doub for a
// test of the commands. The work directory holds the configuration files, the copy and
// the state directories; the storage and global.restore_dir lie apart from it.
type localEnv struct {
	cfg     storageConfig
	storage string // path of the storage, storage.url
	mega    *megaDoub
}

// newLocalEnv writes the configuration of mega-doub with the sections extra after the
// base ones, creates the copy and the restore directories and returns the environment
// that runs bin with it. The storage is not initialized.
func newLocalEnv(t *testing.T, bin, extra string) *localEnv {
	t.Helper()
	e := &localEnv{storage: filepath.Join(t.TempDir(), "storage")}
	e.cfg = storageConfig{dir: t.TempDir(), url: e.storage, snapshotID: "it-commands",
		restoreDir: filepath.Join(t.TempDir(), "restore")}
	must(t, os.MkdirAll(e.copyDir(), 0o755))
	must(t, os.Mkdir(e.cfg.restoreDir, 0o700))
	// An empty variable of global.retry counts as unset.
	vars := []string{passwordVariable + "=" + localPassword, "MAX_RETRIES_TIME=",
		"BACKOFF_INITIAL=", "BACKOFF_STEP=", "BACKOFF_STEP_ATTEMPTS=", "BACKOFF_CAP="}
	e.mega = &megaDoub{bin: bin, config: e.writeConfig(t, "mega-doub.yaml", extra),
		env: environ(vars...), vars: vars, commands: &commandLog{}}
	return e
}

// copyDir returns global.copy_dir of the environment.
func (e *localEnv) copyDir() string {
	return filepath.Join(e.cfg.dir, "copy")
}

// stateDir returns global.state_dir of the environment.
func (e *localEnv) stateDir() string {
	return filepath.Join(e.cfg.dir, "state")
}

// writeConfig writes the base configuration followed by extra into the file name of the
// work directory and returns its path.
func (e *localEnv) writeConfig(t *testing.T, name, extra string) string {
	t.Helper()
	path := filepath.Join(e.cfg.dir, name)
	must(t, os.WriteFile(path, []byte(e.cfg.yaml()+extra), 0o600))
	return path
}

// with returns the runner of the binary of the environment with the configuration file
// config.
func (e *localEnv) with(config string) *megaDoub {
	m := *e.mega
	m.config = config
	return &m
}

// writeFile writes data into the file rel of the copy directory, creating its parents,
// and sets the modification time of the file to at.
func (e *localEnv) writeFile(t *testing.T, rel, data string, at time.Time) {
	t.Helper()
	path := filepath.Join(e.copyDir(), filepath.FromSlash(rel))
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(data), 0o644))
	must(t, os.Chtimes(path, at, at))
}

// randomData returns localRandomSize random bytes.
func randomData() string {
	data := make([]byte, localRandomSize)
	_, _ = rand.Read(data)
	return string(data)
}

// writeTree writes localFiles, localRandom and the files of extra, paths under the copy
// directory to content, an hour in the past.
func (e *localEnv) writeTree(t *testing.T, extra map[string]string) {
	t.Helper()
	at := time.Now().Add(-time.Hour)
	files := maps.Clone(localFiles)
	files[localRandom] = randomData()
	maps.Copy(files, extra)
	for rel, data := range files {
		e.writeFile(t, rel, data, at)
	}
}

// change rewrites top.txt and localRandom with new content and the current time, so
// that the next backup makes a revision with a data chunk of its own.
func (e *localEnv) change(t *testing.T) {
	t.Helper()
	at := time.Now()
	e.writeFile(t, "top.txt", "top 2\n", at)
	e.writeFile(t, localRandom, randomData(), at)
}

// mustRun runs the command with the flags and stops the test unless it exits with 0.
func (e *localEnv) mustRun(t *testing.T, command string, flags ...string) records {
	t.Helper()
	recs, err := e.mega.run(command, flags...)
	must(t, err)
	return recs
}

// backUp writes the tree with extra, initializes the storage, makes revision 1 and
// returns the manifest of the copy directory that revision 1 holds.
func (e *localEnv) backUp(t *testing.T, extra map[string]string) manifest {
	t.Helper()
	e.writeTree(t, extra)
	e.mustRun(t, "init")
	e.mustRun(t, "backup")
	m, err := scanTree(e.copyDir(), nil)
	must(t, err)
	return m
}

// dataChunks returns the paths of the chunk files under the directory chunks of the
// local storage whose size is above limit, in the order of the paths. The nesting of
// the chunk files depends on the storage and is not assumed. No such file is an error.
func dataChunks(storage string, limit int64) ([]string, error) {
	var found []string
	err := filepath.WalkDir(filepath.Join(storage, "chunks"),
		func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			info, err := d.Info()
			if err == nil && info.Size() > limit {
				found = append(found, p)
			}
			return err
		})
	if err == nil && len(found) == 0 {
		err = fmt.Errorf("no chunk file above %d bytes in %s", limit, storage)
	}
	return found, err
}

// removeDataChunk removes the first chunk file of the storage above dataChunkMin: with a
// single revision it holds the data of localRandom.
func (e *localEnv) removeDataChunk(t *testing.T) {
	t.Helper()
	chunks, err := dataChunks(e.storage, dataChunkMin)
	must(t, err)
	must(t, os.Remove(chunks[0]))
}

// filesOf returns the entries of m that are not directories and whose paths keep
// accepts; a nil keep accepts every path.
func filesOf(m manifest, keep func(rel string) bool) manifest {
	out := manifest{}
	for rel, e := range m {
		if e.kind != kindDir && (keep == nil || keep(rel)) {
			out[rel] = e
		}
	}
	return out
}

// storageChanges lists, one line per path in the order of the paths, the changes of the
// tree of a storage from before to after that a check must not make: a changed, new or
// removed file or link, a removed or changed directory and a new directory under
// snapshots, the directory of a snapshot ID. Another new directory without files is not
// a change: the session creates empty service directories when it opens the storage.
func storageChanges(before, after manifest) []string {
	lines := filesOf(before, nil).diff(filesOf(after, nil))
	for rel, e := range before {
		if e.kind != kindDir {
			continue
		}
		if have, ok := after[rel]; !ok {
			lines = append(lines, fmt.Sprintf("%s: missing %s", rel, kindDir))
		} else if d := e.diff(have); d != "" {
			lines = append(lines, rel+": "+d)
		}
	}
	for rel, e := range after {
		_, ok := before[rel]
		if !ok && e.kind == kindDir && strings.HasPrefix(rel, "snapshots/") {
			lines = append(lines, fmt.Sprintf("%s: unexpected %s", rel, kindDir))
		}
	}
	slices.Sort(lines)
	return lines
}

// checkUnchanged runs check, wants the exit code want and no storageChanges of the
// storage, and returns the records of the run.
func (e *localEnv) checkUnchanged(t *testing.T, want int) records {
	t.Helper()
	before, err := scanTree(e.storage, nil)
	must(t, err)
	recs, err := e.mega.run("check")
	wantCode(t, err, want)
	after, err := scanTree(e.storage, nil)
	must(t, err)
	if changes := storageChanges(before, after); len(changes) > 0 {
		t.Errorf("check changed the storage:\n%s", strings.Join(changes, "\n"))
	}
	return recs
}

// wantCode fails the test when the run that ended with err did not exit with want.
func wantCode(t *testing.T, err error, want int) {
	t.Helper()
	if got := exitCode(err); got != want {
		t.Errorf("exit code %d, want %d: %v", got, want, err)
	}
}

// wantTree fails the test when the tree under dir differs from want.
func wantTree(t *testing.T, dir string, want manifest) {
	t.Helper()
	got, err := scanTree(dir, nil)
	must(t, err)
	if diff := want.diff(got); len(diff) > 0 {
		t.Errorf("%s differs:\n%s", dir, strings.Join(diff, "\n"))
	}
}

// wantFiles fails the test when the files and links under dir differ from those of want
// whose paths keep accepts: a restore by patterns restores no other file.
func wantFiles(t *testing.T, dir string, want manifest, keep func(rel string) bool) {
	t.Helper()
	got, err := scanTree(dir, nil)
	must(t, err)
	if diff := filesOf(want, keep).diff(filesOf(got, nil)); len(diff) > 0 {
		t.Errorf("%s differs:\n%s", dir, strings.Join(diff, "\n"))
	}
}

// wantNoVerifyDirs fails the test when a directory of a test restore is left in the
// restore directory of the environment.
func (e *localEnv) wantNoVerifyDirs(t *testing.T) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(e.cfg.restoreDir, ".verify-*"))
	must(t, err)
	if len(left) > 0 {
		t.Errorf("directories of the test restore are left: %v", left)
	}
}
