//go:build integration && linux

// Package integration is documented in manifest.go.
package integration

// cspell:ignore bwlimit doub duplicacy ecdsa keygen nolint rclone rustfs sftp sshd
// cspell:ignore subtests пробел пробелом юникод файл

import (
	"bytes"
	"crypto/aes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	//nolint:staticcheck // S3 backend of duplicacy returns aws-sdk-go v1 errors,
	// and mongo-tools raises the module to v1.55.8 where it is deprecated
	"github.com/aws/aws-sdk-go/aws"
	//nolint:staticcheck // S3 backend of duplicacy returns aws-sdk-go v1 errors,
	// and mongo-tools raises the module to v1.55.8 where it is deprecated
	"github.com/aws/aws-sdk-go/aws/credentials"
	//nolint:staticcheck // S3 backend of duplicacy returns aws-sdk-go v1 errors,
	// and mongo-tools raises the module to v1.55.8 where it is deprecated
	"github.com/aws/aws-sdk-go/aws/session"
	//nolint:staticcheck // S3 backend of duplicacy returns aws-sdk-go v1 errors,
	// and mongo-tools raises the module to v1.55.8 where it is deprecated
	"github.com/aws/aws-sdk-go/service/s3"
	"github.com/rclone/rclone/fs/config/obscure"
)

// rcloneTarget is the name of the local target of every configuration of TestRclone.
const rcloneTarget = "here"

// The variables of the env: references of the S3 remote.
const (
	s3IDVariable     = "MEGA_DOUB_IT_RCLONE_S3_ID"
	s3SecretVariable = "MEGA_DOUB_IT_RCLONE_S3_SECRET"
)

// sftpVariable returns the variable of the env: reference of the secret name of the
// sftp remote.
func sftpVariable(name string) string {
	return "MEGA_DOUB_IT_RCLONE_SFTP_" + strings.ToUpper(name)
}

// rcloneSuite is what the subtests of TestRclone share: the binary, the patched CLI, the
// S3 client of the rustfs of the script, the sshd of the test and the secrets of both
// remotes.
type rcloneSuite struct {
	bin      string
	patched  duplicacyCLI
	endpoint string // host:port of rustfs without a scheme
	s3ID     string
	s3Secret string
	client   *s3.S3
	sshd     *sshServer
	keyPEM   string // encrypted private key of the sftp remote on one line with \n
	keyPass  string
	keyLine  string // longest line of the key, which no output may hold
}

// rcloneRun is a configuration of a subtest of TestRclone in a temporary directory of
// the subtest with the copy and the state directories and a local storage.
type rcloneRun struct {
	suite   *rcloneSuite
	id      string // storage.snapshot_id
	url     string // storage.url
	copyDir string // copy directory of the target
	config  string
	env     []string
	cliEnv  []string
}

// rcloneCompleted is the record "rclone completed".
type rcloneCompleted struct {
	TransferredFiles *int64 `json:"transferred_files"`
	Deletes          *int64 `json:"deletes"`
	Errors           int64  `json:"errors"`
}

// newRcloneSuite checks the programs and the variables of the script, starts sshd with
// the key of the sftp remote and returns the suite.
func newRcloneSuite(t *testing.T) *rcloneSuite {
	t.Helper()
	keygen := requireProgram(t, "ssh-keygen")
	sshd := sshdProgram(t)
	s := &rcloneSuite{
		patched:  duplicacyCLI{name: "patched", bin: requireEnv(t, "MEGA_DOUB_IT_PATCHED")},
		endpoint: requireEnv(t, "MEGA_DOUB_IT_RUSTFS_ENDPOINT"),
		s3ID:     requireEnv(t, "MEGA_DOUB_IT_RUSTFS_ID"),
		s3Secret: requireEnv(t, "MEGA_DOUB_IT_RUSTFS_SECRET"),
	}
	cfg := aws.NewConfig().WithRegion("us-east-1").WithEndpoint(s.endpoint).
		WithCredentials(credentials.NewStaticCredentials(s.s3ID, s.s3Secret, "")).
		WithS3ForcePathStyle(true).WithDisableSSL(true)
	sess, err := session.NewSession(cfg)
	must(t, err)
	s.client = s3.New(sess)
	s.bin = megaDoubBinary(t)
	s.sshd = startSSHD(t, sshd, keygen)
	s.addKey(t, keygen)
	return s
}

// addKey creates the key of the sftp remote, ECDSA in PEM with a passphrase, the only
// encrypted format of key_file_pass, and allows it in authorized_keys of sshd, which
// sshd reads at every login.
func (s *rcloneSuite) addKey(t *testing.T, keygen string) {
	t.Helper()
	s.keyPass = fmt.Sprintf("fake-pass-%d-%d", time.Now().UnixNano(), os.Getpid())
	key := filepath.Join(t.TempDir(), "sftp_key")
	output(t, exec.Command(keygen, "-q", "-t", "ecdsa", "-m", "PEM", "-N", s.keyPass,
		"-C", "mega-doub-it", "-f", key))
	pem, err := os.ReadFile(key)
	must(t, err)
	s.keyPEM, s.keyLine = keyPEMLine(string(pem))
	pub, err := os.ReadFile(key + ".pub")
	must(t, err)
	authorized := filepath.Join(filepath.Dir(s.sshd.knownHosts), "authorized_keys")
	f, err := os.OpenFile(authorized, os.O_WRONLY|os.O_APPEND, 0)
	must(t, err)
	_, err = f.Write(pub)
	must(t, errors.Join(err, f.Close()))
}

// keyPEMLine returns the PEM key as one line with the literal \n of key_pem and the
// longest line of the key.
func keyPEMLine(pem string) (string, string) {
	lines := strings.Split(strings.TrimSpace(pem), "\n")
	longest := ""
	for _, line := range lines {
		if len(line) > len(longest) {
			longest = line
		}
	}
	return strings.Join(lines, `\n`), longest
}

// secrets returns the values that no output of mega-doub may hold.
func (s *rcloneSuite) secrets() []string {
	return []string{s.s3ID, s.s3Secret, s.keyPass, s.keyPEM, s.keyLine}
}

// obscuredToken matches the words that may hold a value of obscure.Obscure: base64url
// without padding of the IV of 16 bytes and at least one byte.
var obscuredToken = regexp.MustCompile(`[A-Za-z0-9_-]{23,}`)

// holdsSecret reports whether data holds one of secrets as it is or obscured by rclone,
// whose random IV makes the obscured form unknown in advance. A word may hold more
// base64url characters than the value, such as the n of \n before it in JSON, so every
// substring of the length of the obscured secret is revealed.
func holdsSecret(data []byte, secrets []string) bool {
	for _, secret := range secrets {
		if bytes.Contains(data, []byte(secret)) {
			return true
		}
	}
	for _, word := range obscuredToken.FindAll(data, -1) {
		for _, secret := range secrets {
			size := base64.RawURLEncoding.EncodedLen(aes.BlockSize + len(secret))
			for i := 0; i+size <= len(word); i++ {
				plain, err := obscure.Reveal(string(word[i : i+size]))
				if err == nil && plain == secret {
					return true
				}
			}
		}
	}
	return false
}

// bucket creates a new bucket with the objects, keys to contents, and returns its name.
func (s *rcloneSuite) bucket(t *testing.T, objects map[string][]byte) string {
	t.Helper()
	name := fmt.Sprintf("mega-doub-it-rclone-%d-%d", time.Now().UnixNano(), os.Getpid())
	_, err := s.client.CreateBucket(&s3.CreateBucketInput{Bucket: aws.String(name)})
	must(t, err)
	for key, data := range objects {
		s.put(t, name, key, data)
	}
	return name
}

// put writes the object key of bucket.
func (s *rcloneSuite) put(t *testing.T, bucket, key string, data []byte) {
	t.Helper()
	_, err := s.client.PutObject(&s3.PutObjectInput{Bucket: aws.String(bucket),
		Key: aws.String(key), Body: bytes.NewReader(data)})
	must(t, err)
}

// remove deletes the object key of bucket.
func (s *rcloneSuite) remove(t *testing.T, bucket, key string) {
	t.Helper()
	_, err := s.client.DeleteObject(&s3.DeleteObjectInput{Bucket: aws.String(bucket),
		Key: aws.String(key)})
	must(t, err)
}

// s3Source returns the YAML of a source id of the target with an S3 remote of
// provider Other at endpoint, host:port without a scheme, and the path path; extra
// holds more fields of the source indented by eight spaces.
func s3Source(id, endpoint, path, extra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "      - id: %s\n        type: rclone\n", id)
	b.WriteString("        remote:\n          type: s3\n          options:\n")
	b.WriteString("            provider: Other\n            region: us-east-1\n")
	fmt.Fprintf(&b, "            endpoint: %s\n", strconv.Quote("http://"+endpoint))
	b.WriteString("          secrets:\n")
	fmt.Fprintf(&b, "            access_key_id: %s\n", strconv.Quote("env:"+s3IDVariable))
	fmt.Fprintf(&b, "            secret_access_key: %s\n",
		strconv.Quote("env:"+s3SecretVariable))
	fmt.Fprintf(&b, "        path: %s\n", strconv.Quote(path))
	b.WriteString(extra)
	return b.String()
}

// sftpSource returns the YAML of a source id of the target with the sftp remote of the
// sshd of the suite at the absolute directory path; extra is as in s3Source.
func (s *rcloneSuite) sftpSource(id, path, extra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "      - id: %s\n        type: rclone\n", id)
	b.WriteString("        remote:\n          type: sftp\n          options:\n")
	fmt.Fprintf(&b, "            port: %s\n", strconv.Quote(strconv.Itoa(s.sshd.port)))
	fmt.Fprintf(&b, "            known_hosts_file: %s\n", strconv.Quote(s.sshd.knownHosts))
	b.WriteString("          secrets:\n")
	for _, name := range []string{"host", "user", "key_pem", "key_file_pass"} {
		ref := strconv.Quote("env:" + sftpVariable(name))
		fmt.Fprintf(&b, "            %s: %s\n", name, ref)
	}
	fmt.Fprintf(&b, "        path: %s\n", strconv.Quote(path))
	b.WriteString(extra)
	return b.String()
}

// newRun writes the configuration with the fields of global, indented by two spaces,
// added to global and the sources of the target here, and runs init.
func (s *rcloneSuite) newRun(t *testing.T, global string, sources ...string) *rcloneRun {
	t.Helper()
	work := t.TempDir()
	id := fmt.Sprintf("it-rclone-%d-%d", time.Now().UnixNano(), os.Getpid())
	password := "fake-" + id + "-password"
	base := storageConfig{dir: work, url: filepath.Join(work, "storage"), snapshotID: id}
	text := strings.Replace(base.yaml(), "global:\n", "global:\n"+global, 1)
	text += "targets:\n  - name: " + rcloneTarget + "\n    transport: local\n    sources:\n"
	text += strings.Join(sources, "")
	r := &rcloneRun{suite: s, id: id, url: base.url,
		copyDir: filepath.Join(work, "copy", rcloneTarget)}
	r.config = filepath.Join(work, "mega-doub.yaml")
	must(t, os.WriteFile(r.config, []byte(text), 0o600))
	vars := []string{passwordVariable + "=" + password, s3IDVariable + "=" + s.s3ID,
		s3SecretVariable + "=" + s.s3Secret, sftpVariable("host") + "=" + loopback,
		sftpVariable("user") + "=" + s.sshd.user, sftpVariable("key_pem") + "=" + s.keyPEM,
		sftpVariable("key_file_pass") + "=" + s.keyPass}
	// An empty variable of global.retry counts as unset, so global.retry of the file
	// applies.
	for _, name := range []string{"MAX_RETRIES_TIME", "BACKOFF_INITIAL", "BACKOFF_STEP",
		"BACKOFF_STEP_ATTEMPTS", "BACKOFF_CAP"} {
		vars = append(vars, name+"=")
	}
	r.env = environ(vars...)
	r.cliEnv = environ("DUPLICACY_PASSWORD=" + password)
	r.mega(t, "init", 0)
	return r
}

// start starts the command of mega-doub with the configuration of the run.
func (r *rcloneRun) start(t *testing.T, command string) *megaRun {
	t.Helper()
	return startMega(t, r.suite.bin, r.config, r.env, command)
}

// mega runs the command of mega-doub, see wait.
func (r *rcloneRun) mega(t *testing.T, command string, want int) records {
	t.Helper()
	return r.wait(t, r.start(t, command), want)
}

// wait waits for the command, stops the test at an exit code other than want and
// returns the records of its stderr. Neither stdout nor stderr may hold a secret, also
// an obscured one.
func (r *rcloneRun) wait(t *testing.T, run *megaRun, want int) records {
	t.Helper()
	err := run.finish()
	for name, out := range map[string][]byte{"stdout": run.stdout.Bytes(),
		"stderr": run.stderr.Bytes()} {
		if holdsSecret(out, r.suite.secrets()) {
			t.Errorf("%s of mega-doub %s holds a secret", name, run.command)
		}
	}
	if code := exitCode(err); code != want {
		t.Fatalf("mega-doub %s: exit code %d, want %d: %v\n%s", run.command, code, want,
			err, run.stderr.String())
	}
	return parseRecords(run.stderr.Bytes())
}

// backup runs backup with the exit code want and checks that it created revision rev.
func (r *rcloneRun) backup(t *testing.T, rev, want int) records {
	t.Helper()
	recs := r.mega(t, "backup", want)
	var got backupCompleted
	must(t, recs.decode("backup completed", &got))
	if got.Revision != rev {
		t.Fatalf("backup created revision %d, want %d", got.Revision, rev)
	}
	return recs
}

// restore restores revision rev with the patched CLI into a new directory and returns
// the directory.
func (r *rcloneRun) restore(t *testing.T, rev int) string {
	t.Helper()
	repo := cliRepo{bin: r.suite.patched.bin, dir: t.TempDir(), env: r.cliEnv,
		commands: &commandLog{}}
	_, err := repo.run("init", "-e", r.id, r.url)
	must(t, err)
	_, err = repo.run("restore", "-r", strconv.Itoa(rev), "-ignore-owner")
	must(t, err)
	return repo.dir
}

// checkRevision runs the backup of revision rev of the only source id, which must
// transfer files and delete deletes objects, and compares the copy and the restored
// revision with objects.
func (r *rcloneRun) checkRevision(t *testing.T, rev int, id string,
	objects map[string][]byte, files, deletes int64) {
	t.Helper()
	recs := r.backup(t, rev, 0)
	var done rcloneCompleted
	must(t, recs.decode("rclone completed", &done))
	if done.TransferredFiles == nil || done.Deletes == nil {
		t.Fatalf("r%d: record rclone completed lacks transferred_files or deletes", rev)
	}
	if *done.TransferredFiles != files || *done.Deletes != deletes {
		t.Errorf("r%d: transferred %d files and deleted %d, want %d and %d", rev,
			*done.TransferredFiles, *done.Deletes, files, deletes)
	}
	want := contentHashes(objects)
	checkTree(t, fmt.Sprintf("r%d copy", rev), filepath.Join(r.copyDir, id), want)
	restored := filepath.Join(r.restore(t, rev), rcloneTarget, id)
	checkTree(t, fmt.Sprintf("r%d restore", rev), restored, want)
}

// contentHashes maps the keys of objects to the SHA256 of their contents.
func contentHashes(objects map[string][]byte) map[string]string {
	hashes := map[string]string{}
	for key, data := range objects {
		sum := sha256.Sum256(data)
		hashes[key] = hex.EncodeToString(sum[:])
	}
	return hashes
}

// fileHashes maps the paths of the regular files of m to their SHA256; the other entries
// are left out, apart from a link, which maps to "symlink".
func fileHashes(m manifest) map[string]string {
	hashes := map[string]string{}
	for p, e := range m {
		switch e.kind {
		case kindFile:
			hashes[p] = e.sha256
		case kindSymlink:
			hashes[p] = kindSymlink
		}
	}
	return hashes
}

// diffHashes lists the differences of got from want, paths to SHA256, one line per path
// in the order of the paths.
func diffHashes(want, got map[string]string) []string {
	paths := slices.Sorted(maps.Keys(want))
	for p := range got {
		if _, ok := want[p]; !ok {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	var lines []string
	for _, p := range paths {
		w, inWant := want[p]
		g, inGot := got[p]
		switch {
		case !inGot:
			lines = append(lines, p+": missing")
		case !inWant:
			lines = append(lines, p+": unexpected")
		case w != g:
			lines = append(lines, fmt.Sprintf("%s: sha256 %.12s, want %.12s", p, g, w))
		}
	}
	return lines
}

// checkTree compares the files under root with want; a partial file *.part counts as
// any other file.
func checkTree(t *testing.T, what, root string, want map[string]string) {
	t.Helper()
	m, err := scanTree(root, nil)
	must(t, err)
	for _, line := range diffHashes(want, fileHashes(m)) {
		t.Errorf("%s: %s", what, line)
	}
}

// writeFiles writes files, slash-separated paths to contents, under dir.
func writeFiles(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for p, data := range files {
		path := filepath.Join(dir, filepath.FromSlash(p))
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		must(t, os.WriteFile(path, data, 0o644))
	}
}

// rcloneOutputs checks the records "rclone output" against secrets and objects, source
// ids to their secrets and object names: a record of a source holds no secret of
// another and has no object of another, also with a suffix, a record without a source
// holds no secret. It returns the problems and the counts.
func rcloneOutputs(recs records, target string,
	secrets, objects map[string][]string) ([]string, int, int) {
	var problems []string
	counts := map[string]int{}
	unattributed, total := 0, 0
	for _, rec := range recs {
		if rec.msg != "rclone output" {
			continue
		}
		total++
		var fields map[string]any
		if err := json.Unmarshal(rec.raw, &fields); err != nil {
			problems = append(problems, fmt.Sprintf("record %d: %v", total, err))
			continue
		}
		gotTarget, _ := fields["target"].(string)
		source, _ := fields["source"].(string)
		var foreign []string
		switch _, known := secrets[source]; {
		case gotTarget == "" && source == "":
			unattributed++
			for _, values := range secrets {
				foreign = append(foreign, values...)
			}
		case gotTarget != target || !known:
			problems = append(problems, fmt.Sprintf("record %d of %s/%s", total,
				gotTarget, source))
			continue
		default:
			counts[source]++
			for id, values := range secrets {
				if id != source {
					foreign = append(foreign, values...)
				}
			}
		}
		if holdsSecret(rec.raw, foreign) {
			problems = append(problems, fmt.Sprintf("record %d of %q holds a secret of "+
				"another source", total, source))
		}
		object, _ := fields["object"].(string)
		for _, id := range slices.Sorted(maps.Keys(objects)) {
			if source == "" || id == source || object == "" {
				continue
			}
			for _, name := range objects[id] {
				if strings.HasPrefix(object, name) {
					problems = append(problems, fmt.Sprintf("record %d of %q has the "+
						"object %q of the source %q", total, source, object, id))
				}
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(secrets)) {
		if counts[id] == 0 {
			problems = append(problems, "no record of the source "+id)
		}
	}
	return problems, unattributed, total
}

// attemptLevels checks the records "rclone attempt failed" of one source: at least two,
// each WARN but the last one, which is ERROR. It returns the problems.
func attemptLevels(attempts []map[string]any) []string {
	if len(attempts) < 2 {
		return []string{fmt.Sprintf("%d records rclone attempt failed, want 2 or more",
			len(attempts))}
	}
	var problems []string
	for i, fields := range attempts {
		want := "WARN"
		if i == len(attempts)-1 {
			want = "ERROR"
		}
		if level, _ := fields["level"].(string); level != want {
			problems = append(problems, fmt.Sprintf("attempt record %d has level %q, "+
				"want %q", i+1, level, want))
		}
	}
	return problems
}

// partialName reports whether name is a partial file of rclone for the file file:
// <file>.<8 hex digits>.part.
func partialName(file, name string) bool {
	pattern := `^` + regexp.QuoteMeta(file) + `\.[0-9a-f]{8}\.part$`
	return regexp.MustCompile(pattern).MatchString(name)
}

// hasPartial reports whether dir holds a partial file of rclone for the file file.
func hasPartial(dir, file string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return partialName(file, e.Name())
	})
}

// testS3 backs up three revisions of a bucket with nested keys and a key with a space
// and Unicode: the first takes every object, the second transfers nothing, the third
// copies a changed object again and drops a removed one.
func (s *rcloneSuite) testS3(t *testing.T) {
	objects := map[string][]byte{
		"top.txt":        []byte("top\n"),
		"a/b/c/deep.bin": randomBytes(1, 64<<10),
		"dir ёж/файл с пробелом.txt": []byte("юникод и пробел\n"),
		"change.txt": []byte("first\n"),
		"gone.txt":   []byte("gone\n"),
	}
	bucket := s.bucket(t, objects)
	extra := "        delete_removed: true\n"
	r := s.newRun(t, "", s3Source("s3", s.endpoint, bucket, extra))
	r.checkRevision(t, 1, "s3", objects, 5, 0)
	r.checkRevision(t, 2, "s3", objects, 0, 0)
	// Another size, so the change does not depend on the precision of the times.
	objects["change.txt"] = []byte("second and longer\n")
	s.put(t, bucket, "change.txt", objects["change.txt"])
	delete(objects, "gone.txt")
	s.remove(t, bucket, "gone.txt")
	r.checkRevision(t, 3, "s3", objects, 1, 1)
}

// testFilters backs up one bucket with the filters of both syntaxes: the revision holds
// only the selected objects of each source.
func (s *rcloneSuite) testFilters(t *testing.T) {
	objects := map[string][]byte{
		"keep/a.txt":  []byte("a\n"),
		"keep/b.tmp":  []byte("b\n"),
		"other/c.txt": []byte("c\n"),
	}
	bucket := s.bucket(t, objects)
	glob := "        filter_syntax: rclone\n        filters: ['+ /keep/**', '- **']\n"
	re := "        filter_syntax: regexp\n" +
		`        filters: ['- \.tmp$', '+ ^keep/', '- .']` + "\n"
	r := s.newRun(t, "", s3Source("glob", s.endpoint, bucket, glob),
		s3Source("re", s.endpoint, bucket, re))
	r.backup(t, 1, 0)
	root := r.restore(t, 1)
	selected := map[string][]string{"glob": {"keep/a.txt", "keep/b.tmp"},
		"re": {"keep/a.txt"}}
	for id, keys := range selected {
		picked := map[string][]byte{}
		for _, key := range keys {
			picked[key] = objects[key]
		}
		want := contentHashes(picked)
		checkTree(t, id+" copy", filepath.Join(r.copyDir, id), want)
		checkTree(t, id+" restore", filepath.Join(root, rcloneTarget, id), want)
	}
}

// testSFTP backs up a directory behind the sshd of the test with the encrypted key from
// the secrets.
func (s *rcloneSuite) testSFTP(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{
		"top.txt":      []byte("top\n"),
		"a/b/deep.bin": randomBytes(2, 64<<10),
		"dir ёж/файл с пробелом.txt": []byte("юникод и пробел\n"),
	}
	writeFiles(t, dir, files)
	r := s.newRun(t, "", s.sftpSource("sftp", dir, ""))
	r.checkRevision(t, 1, "sftp", files, 3, 0)
}

// testParallel backs up an S3 and an sftp source with log_level debug. bwlimit_file
// makes each copy last about four seconds, so the partial files of both sources exist
// at one moment only when the copies run in parallel.
func (s *rcloneSuite) testParallel(t *testing.T) {
	objects := map[string][]byte{"one.txt": []byte("one\n"),
		"two.bin": randomBytes(3, 256<<10)}
	bucket := s.bucket(t, objects)
	dir := t.TempDir()
	files := map[string][]byte{"three.txt": []byte("three\n"),
		"four.bin": randomBytes(4, 256<<10)}
	writeFiles(t, dir, files)
	slow := "        flags:\n          bwlimit_file: '64k'\n"
	r := s.newRun(t, "  log_level: debug\n", s3Source("s3", s.endpoint, bucket, slow),
		s.sftpSource("sftp", dir, slow))
	run := r.start(t, "backup")
	s3Dir, sftpDir := filepath.Join(r.copyDir, "s3"), filepath.Join(r.copyDir, "sftp")
	deadline := time.Now().Add(time.Minute)
	together := false
	for !together && time.Now().Before(deadline) {
		together = hasPartial(s3Dir, "two.bin") && hasPartial(sftpDir, "four.bin")
		time.Sleep(50 * time.Millisecond)
	}
	recs := r.wait(t, run, 0)
	if !together {
		t.Error("no moment in a minute with partial files of both sources in the copy")
	}
	var done backupCompleted
	must(t, recs.decode("backup completed", &done))
	if done.Revision != 1 {
		t.Fatalf("backup created revision %d, want 1", done.Revision)
	}
	checkTree(t, "s3 copy", filepath.Join(r.copyDir, "s3"), contentHashes(objects))
	checkTree(t, "sftp copy", filepath.Join(r.copyDir, "sftp"), contentHashes(files))
	secrets := map[string][]string{"s3": {s.s3ID, s.s3Secret},
		"sftp": {s.keyPass, s.keyPEM, s.keyLine}}
	objectNames := map[string][]string{"s3": {"one.txt", "two.bin"},
		"sftp": {"three.txt", "four.bin"}}
	problems, unattributed, total := rcloneOutputs(recs, rcloneTarget, secrets,
		objectNames)
	for _, problem := range problems {
		t.Error(problem)
	}
	t.Logf("records rclone output without a source: %d of %d", unattributed, total)
}

// testUnreachable backs up an S3 source on a closed port and a working one: the first
// fails after the attempts of a short global.retry, the run exits with 1.
func (s *rcloneSuite) testUnreachable(t *testing.T) {
	objects := map[string][]byte{"live.txt": []byte("live\n")}
	bucket := s.bucket(t, objects)
	closed := net.JoinHostPort(loopback, strconv.Itoa(freePort(t)))
	retry := "  retry:\n    max_retries_time: 1s\n    backoff_initial: 100ms\n" +
		"    backoff_step: 100ms\n    backoff_step_attempts: 1\n    backoff_cap: 100ms\n"
	flags := "        flags:\n          low_level_retries: '1'\n"
	r := s.newRun(t, retry, s3Source("dead", closed, bucket, flags),
		s3Source("live", s.endpoint, bucket, ""))
	recs := r.backup(t, 1, 1)
	dead := map[string]string{"target": rcloneTarget, "source": "dead"}
	failed := recs.find("source failed", dead)
	if len(failed) != 1 {
		t.Errorf("%d records source failed of dead, want 1", len(failed))
	} else if msg, _ := failed[0]["error"].(string); msg == "" {
		t.Errorf("record source failed of dead has no error: %v", failed[0])
	}
	attempts := recs.find("rclone attempt failed", dead)
	t.Logf("records rclone attempt failed of dead: %d", len(attempts))
	for _, problem := range attemptLevels(attempts) {
		t.Error(problem)
	}
	if len(attempts) > 12 {
		t.Errorf("%d records rclone attempt failed of dead, want 12 or fewer",
			len(attempts))
	}
	wantRecord(t, recs, "rclone completed",
		map[string]string{"target": rcloneTarget, "source": "live"})
	restored := filepath.Join(r.restore(t, 1), rcloneTarget, "live")
	checkTree(t, "live restore", restored, contentHashes(objects))
}

// testInterrupt sends SIGINT to backup while bwlimit slows the copy of a large object:
// the run exits with 4 and logs interrupted, and post of the source runs.
func (s *rcloneSuite) testInterrupt(t *testing.T) {
	bucket := s.bucket(t, map[string][]byte{"big.bin": randomBytes(5, 8<<20)})
	marker := filepath.Join(t.TempDir(), "post")
	extra := "        flags:\n          bwlimit: '1M'\n        hooks:\n          post:\n" +
		fmt.Sprintf("            command: [touch, %s]\n", strconv.Quote(marker)) +
		"            run_on: local\n"
	r := s.newRun(t, "", s3Source("big", s.endpoint, bucket, extra))
	run := r.start(t, "backup")
	dst := filepath.Join(r.copyDir, "big")
	deadline := time.Now().Add(time.Minute)
	for !hasPartial(dst, "big.bin") {
		if time.Now().After(deadline) {
			_ = run.cmd.Process.Kill()
			_ = run.finish()
			t.Fatalf("no partial file of big.bin in %s in a minute:\n%s", dst,
				run.stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err == nil {
		_ = run.cmd.Process.Kill()
		_ = run.finish()
		t.Fatalf("post of the source ran before the interruption:\n%s",
			run.stderr.String())
	}
	must(t, run.cmd.Process.Signal(os.Interrupt))
	recs := r.wait(t, run, 4)
	wantRecord(t, recs, "interrupted", nil)
	if done := recs.find("rclone completed", nil); len(done) > 0 {
		t.Errorf("records rclone completed after the interruption: %v", done)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("post of the source did not run after the interruption: %v", err)
	}
}
