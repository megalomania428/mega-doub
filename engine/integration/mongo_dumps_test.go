//go:build integration && linux

package integration

// cspell:ignore duplicacy mongoimport mongorestore

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/dump"
)

// TestMongoDumps backs up two databases of a server of every version in parallel with
// mega-doub and the forms of the source mongodb – format bson into directories and into
// dump.archive, and format json – into one revision. The copies that the patched CLI
// restores from it go with mongorestore and mongoimport of the container of the server
// into new databases, which must equal the source. A second backup without changes of
// the data must give the same files.
func TestMongoDumps(t *testing.T) {
	s := newMongoStand(t)
	patched := duplicacyCLI{name: "patched", bin: requireEnv(t, "MEGA_DOUB_IT_PATCHED")}
	bin := megaDoubBinary(t)
	for _, version := range s.versions {
		t.Run("mongo"+version, func(t *testing.T) {
			t.Parallel()
			newMongoDumpsScenario(t, s, version, bin, patched).run(t)
		})
	}
}

// run runs the steps of the scenario in order, each a subtest; a failed step ends the
// scenario.
func (s *mongoDumpsScenario) run(t *testing.T) {
	t.Helper()
	steps := []struct {
		name string
		step func(t *testing.T)
	}{
		{name: "init", step: func(t *testing.T) { s.wait(t, s.start(t, "init"), 0) }},
		{name: "r1/backup", step: func(t *testing.T) { s.checkSkipped(t, s.backup(t, 1)) }},
		// The restored directory is a temporary directory of the step: everything that
		// reads it runs in the step.
		{name: "r1/restore", step: func(t *testing.T) {
			restored := s.restore(t, 1)
			s.restored = mongoDumpsSums(t, restored)
			s.checkFiles(t, restored)
			s.load(t, restored)
		}},
		{name: "r2/backup", step: func(t *testing.T) { s.backup(t, 2) }},
		{name: "r2/restore", step: s.checkRepeat},
	}
	for _, st := range steps {
		if !t.Run(st.name, st.step) {
			return
		}
	}
}

// checkSkipped wants the records of the skipped database mongoDumpsSkip and of the
// skipped collections mongoDumpsExcluded from every source.
func (s *mongoDumpsScenario) checkSkipped(t *testing.T, recs records) {
	t.Helper()
	for _, f := range mongoDumpsForms {
		wantRecord(t, recs, "source item skipped", map[string]string{
			"target": mongoDumpsTarget, "source": f.source, "item": mongoDumpsSkip,
			"reason": "matched by databases_exclude"})
		for _, db := range []string{mongoDumpsA, mongoDumpsB} {
			wantRecord(t, recs, "source item skipped", map[string]string{
				"target": mongoDumpsTarget, "source": f.source,
				"item":   db + "." + mongoDumpsExcluded,
				"reason": "matched by collections_exclude"})
		}
	}
}

// checkFiles checks the files of the forms in the restored directory root: the encoded
// directories of mongoDumpsA and mongoDumpsB only, no file of mongoDumpsExcluded, an
// archive without their namespaces and the files of json of the collections with
// documents and of the empty collection.
func (s *mongoDumpsScenario) checkFiles(t *testing.T, root string) {
	t.Helper()
	dbs := slices.Sorted(slices.Values([]string{mongoDumpsFile(t, mongoDumpsA),
		mongoDumpsFile(t, mongoDumpsB)}))
	dir := filepath.Join(root, mongoDumpsTarget, "dir")
	if got := dirNames(t, dir); !slices.Equal(got, dbs) {
		t.Errorf("directories of the source dir = %q, want %q", got, dbs)
	}
	for _, db := range dbs {
		for _, name := range dirNames(t, filepath.Join(dir, db)) {
			if strings.HasPrefix(name, mongoDumpsExcluded+".") {
				t.Errorf("source dir has %s/%s", db, name)
			}
		}
	}
	archiveDir := filepath.Join(root, mongoDumpsTarget, "archive")
	if got := dirNames(t, archiveDir); !slices.Equal(got, []string{"dump.archive"}) {
		t.Errorf("files of the source archive = %q, want dump.archive", got)
	}
	for _, ns := range archivePrelude(t, filepath.Join(archiveDir, "dump.archive")) {
		if strings.HasPrefix(ns, mongoDumpsSkip+".") ||
			strings.HasSuffix(ns, "."+mongoDumpsExcluded) {
			t.Errorf("the archive has the namespace %q", ns)
		}
	}
	jsonDir := filepath.Join(root, mongoDumpsTarget, "json")
	if got := dirNames(t, jsonDir); !slices.Equal(got, dbs) {
		t.Errorf("directories of the source json = %q, want %q", got, dbs)
	}
	files := map[string][]string{
		mongoDumpsA: {"empty.json", "items.json", "types.json"},
		mongoDumpsB: {mongoDumpsFile(t, mongoDumpsSpaced) + ".json"},
	}
	for db, want := range files {
		got := dirNames(t, filepath.Join(jsonDir, mongoDumpsFile(t, db)))
		if want = slices.Sorted(slices.Values(want)); !slices.Equal(got, want) {
			t.Errorf("files of json of %q = %q, want %q", db, got, want)
		}
	}
}

// load loads the forms of the restored directory root of r1 into the databases with the
// prefixes of the forms: mongorestore of the directories and of the archive with the
// names of the source, mongoimport of every file of json into the collection of its
// decoded name. Every load must equal its database of the source.
func (s *mongoDumpsScenario) load(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, mongoDumpsTarget, "dir")
	args := []string{"--dir=" + dir, "--stopOnError"}
	for _, db := range []string{mongoDumpsA, mongoDumpsB} {
		args = append(args, "--nsFrom="+mongoDumpsFile(t, db)+".$coll$",
			"--nsTo=dir_"+db+".$coll$")
	}
	must(t, s.server.mongorestore(args...))
	args = []string{"--archive=" + filepath.Join(root, mongoDumpsTarget, "archive",
		"dump.archive"), "--stopOnError"}
	for _, db := range []string{mongoDumpsA, mongoDumpsB} {
		args = append(args, "--nsFrom="+db+".$coll$", "--nsTo=arc_"+db+".$coll$")
	}
	must(t, s.server.mongorestore(args...))
	for _, db := range []string{mongoDumpsA, mongoDumpsB} {
		dbDir := filepath.Join(root, mongoDumpsTarget, "json", mongoDumpsFile(t, db))
		for _, file := range dirNames(t, dbDir) {
			name, ok := dump.ItemName(strings.TrimSuffix(file, ".json"))
			if !ok {
				t.Fatalf("%s/%s is not a file of a collection", dbDir, file)
			}
			must(t, s.server.mongoimport("--db=json_"+db, "--collection="+name,
				"--file="+filepath.Join(dbDir, file), "--stopOnError"))
		}
	}
	for _, f := range mongoDumpsForms {
		for _, db := range []string{mongoDumpsA, mongoDumpsB} {
			s.compareLoad(t, db, f.prefix+db, f.full)
		}
	}
}

// checkRepeat wants the same files in the copy directory after r1 and after r2, whose
// backup had no changes of the data, and restores r2, which must equal both.
func (s *mongoDumpsScenario) checkRepeat(t *testing.T) {
	diffSums(t, "copy after r2", s.sums[2], s.sums[1])
	restored := s.restore(t, 2)
	diffSums(t, "restore of r2", mongoDumpsSums(t, restored), s.sums[1])
	diffSums(t, "restore of r1", s.restored, s.sums[1])
}
