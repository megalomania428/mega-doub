// cspell:ignore duplicacy

// Package config is documented in config.go.
package config

import (
	"fmt"
	"math/bits"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/units"
)

// Result holds the problems and the warnings that Validate found, each sorted by
// position.
type Result struct {
	Problems []Problem
	Warnings []Problem
}

// Err returns nil without problems and *Error with the problems otherwise.
func (r Result) Err() error {
	if len(r.Problems) == 0 {
		return nil
	}
	return &Error{Problems: r.Problems}
}

// Add adds the problem p of a rule outside Validate, such as a rule of a command, and
// keeps the problems sorted by position as Validate does.
func (r *Result) Add(p Problem) {
	r.Problems = append(r.Problems, p)
	sortProblems(r.Problems)
}

// Validate checks the loaded configuration by the rules of its sections in the order
// of the schema. It does not touch the file system.
func Validate(l *Loaded) Result {
	v := &validator{l: l, rejected: map[string]bool{}}
	v.global()
	v.retry()
	v.vault()
	v.storage()
	v.prune()
	v.check()
	v.targets()
	v.wholeWarnings()
	v.secrets()
	sortProblems(v.problems)
	sortProblems(v.warnings)
	return Result{Problems: v.problems, Warnings: v.warnings}
}

// validator collects the problems and the warnings of one configuration.
type validator struct {
	l        *Loaded
	problems []Problem
	warnings []Problem
	// rejected are the paths of the storage.keys that storageKeys reported.
	rejected map[string]bool
}

// problem records a problem of the field at path at the position of the field.
func (v *validator) problem(path, msg string) {
	line, column := v.position(path)
	v.problems = append(v.problems, Problem{File: v.l.Path, Line: line, Column: column,
		Path: path, Message: msg})
}

// warning records a warning about the field at path at the position of the field.
func (v *validator) warning(path, msg string) {
	line, column := v.position(path)
	v.warnings = append(v.warnings, Problem{File: v.l.Path, Line: line, Column: column,
		Path: path, Message: msg})
}

// keyProblem records a problem of the present key at path, a forbidden or a repeated
// one, at the position of the key.
func (v *validator) keyProblem(path, msg string) {
	line, column, _ := v.l.Pos(path)
	v.problems = append(v.problems, Problem{File: v.l.Path, Line: line, Column: column,
		Path: path, Message: msg})
}

// position returns where a problem of the field at path is reported: its value when
// the key is present, an explicit null included, otherwise the key of the nearest
// present ancestor, or the start of the document when there is none.
func (v *validator) position(path string) (line, column int) {
	if v.l.Has(path) {
		line, column, _ = v.l.ValuePos(path)
		return line, column
	}
	if parent := v.l.ancestor(path, ""); parent != "" {
		line, column, _ = v.l.Pos(parent)
		return line, column
	}
	return 1, 1
}

// Problem returns the problem msg of the field at path where Validate reports a problem
// of the field: at its value when the key is present, an explicit null included,
// otherwise at the key of the nearest present ancestor or at the start of the document.
// A command reports a rule of its own on the configuration with it.
func (l *Loaded) Problem(path, msg string) Problem {
	line, column := (&validator{l: l}).position(path)
	return Problem{File: l.Path, Line: line, Column: column, Path: path, Message: msg}
}

// required reports an empty value of a required field, an explicit null included, as
// required without the checks of its format, and tells whether the value is set.
func (v *validator) required(path, value string) bool {
	if value != "" {
		return true
	}
	v.problem(path, "required")
	return false
}

// quoted returns the value quoted and followed by a space to start a message, or
// nothing for an empty value.
func quoted(value string) string {
	if value == "" {
		return ""
	}
	return fmt.Sprintf("%q ", value)
}

// instanceName is the pattern of global.instance.
var instanceName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// progressElements are the elements of global.progress in the order of its default.
var progressElements = []string{"bytes", "elapsed", "rate", "bar", "percent", "eta"}

// global checks the global section.
func (v *validator) global() {
	g := v.l.Config.Global
	if !instanceName.MatchString(g.Instance) {
		v.problem("global.instance", quoted(g.Instance)+"must match "+instanceName.String())
	}
	copyDir := v.absolute("global.copy_dir", g.CopyDir)
	stateDir := v.absolute("global.state_dir", g.StateDir)
	if copyDir && stateDir {
		v.directories(g.CopyDir, g.StateDir)
	}
	if v.absolute("global.restore_dir", g.RestoreDir) {
		v.nested("global.restore_dir", g.RestoreDir,
			namedDir{"global.copy_dir", g.CopyDir}, namedDir{"global.state_dir", g.StateDir})
	}
	if g.ParallelTargets < 1 {
		v.problem("global.parallel_targets", "must be at least 1")
	}
	if g.ParallelSources < 1 {
		v.problem("global.parallel_sources", "must be at least 1")
	}
	v.progress(g.Progress)
	if g.Timeout <= 0 {
		v.problem("global.timeout", "must be greater than zero")
	}
}

// progress checks the elements of global.progress: each one is known and given once,
// an unknown repeat gets both problems.
func (v *validator) progress(elements ProgressElements) {
	seen := map[string]bool{}
	for i, element := range elements {
		item := fmt.Sprintf("global.progress[%d]", i)
		if !slices.Contains(progressElements, element) {
			v.problem(item,
				quoted(element)+"must be one of "+strings.Join(progressElements, ", "))
		}
		if seen[element] {
			v.problem(item, quoted(element)+"is not unique")
		}
		seen[element] = true
	}
}

// absolute reports a directory that is not an absolute path and tells whether it is.
func (v *validator) absolute(path, dir string) bool {
	if filepath.IsAbs(dir) {
		return true
	}
	v.problem(path, quoted(dir)+"must be an absolute path")
	return false
}

// directories reports equal or nested global.copy_dir and global.state_dir. The paths
// are compared as written after cleaning, links and letter case are not resolved.
func (v *validator) directories(copyDir, stateDir string) {
	switch {
	case filepath.Clean(copyDir) == filepath.Clean(stateDir):
		v.problem("global.state_dir", "must differ from global.copy_dir")
	case within(copyDir, stateDir):
		v.problem("global.state_dir", "must not be inside global.copy_dir")
	case within(stateDir, copyDir):
		v.problem("global.copy_dir", "must not be inside global.state_dir")
	}
}

// within tells whether the path child is inside the path parent or equal to it.
func within(parent, child string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, "../")))
}

// retry checks global.retry by the effective values of Loaded.Retry, after the
// overrides from the environment, as go-lib-ci uses them: a zero or negative backoff
// value selects its default, max_retries_time is not checked.
func (v *validator) retry() {
	r := v.l.Retry
	initial := effective(r.BackoffInitial, defaultBackoffInitial)
	step := effective(r.BackoffStep, defaultBackoffStep)
	limit := effective(r.BackoffCap, defaultBackoffCap)
	attempts := r.BackoffStepAttempts
	if attempts <= 0 {
		attempts = defaultBackoffStepAttempts
	}
	if limit < initial {
		v.retryProblem([]string{"backoff_cap", "backoff_initial"}, fmt.Sprintf(
			"must not be less than backoff_initial: effective %q < %q",
			limit.String(), initial.String()))
	}
	// go-lib-ci computes the backoff cycle (cap/step + 1) * attempts in int, a cycle
	// that overflows to zero divides by zero there.
	hi, lo := bits.Mul64(uint64(limit/step)+1, uint64(attempts))
	if hi != 0 || lo >= 1<<63 {
		v.retryProblem([]string{"backoff_step_attempts", "backoff_cap", "backoff_step"},
			"is too large: the backoff cycle overflows int")
	}
}

// effective returns the duration, or def when it is zero or negative.
func effective(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// retryProblem records a problem of global.retry.<fields[0]> that the values of the
// fields decide. When one of them comes from the environment, the variable of the
// first such field names the file of the problem, which has no position; otherwise
// the problem is at the field in the file.
func (v *validator) retryProblem(fields []string, msg string) {
	path := "global.retry." + fields[0]
	for _, field := range fields {
		if name, ok := v.l.retryFrom[field]; ok {
			v.problems = append(v.problems, Problem{File: "<env " + name + ">", Path: path,
				Message: msg})
			return
		}
	}
	v.problem(path, msg)
}

// vault checks the vault section. vault.address and vault.token are required when a
// reference uses Vault, vault.token itself and the fields forbidden for local targets
// left out.
func (v *validator) vault() {
	c := v.l.Config.Vault
	if v.usesVault() {
		v.required("vault.address", c.Address)
		v.required("vault.token", string(c.Token))
	}
	if c.Address != "" {
		scheme, msg := vaultAddress(c.Address)
		switch {
		case msg != "":
			v.problem("vault.address", msg)
		case scheme == "http":
			v.warning("vault.address", "vault token is sent in clear text")
		}
	}
	if strings.HasPrefix(string(c.Token), "vault:") {
		v.problem("vault.token", "must not be a vault: reference")
	}
	if c.Timeout <= 0 {
		v.problem("vault.timeout", "must be greater than zero")
	}
	if c.CAFile != "" {
		v.absolute("vault.ca_file", c.CAFile)
	}
}

// usesVault tells whether a reference uses Vault, vault.token and the fields forbidden
// for local targets left out. The prefix is checked as written, so a malformed vault:
// reference counts too.
func (v *validator) usesVault() bool {
	skip := v.localSecrets()
	skip["vault.token"] = true
	uses := false
	WalkRefs(v.l.Config, func(path string, ref *secret.Ref) {
		if !skip[path] && strings.HasPrefix(string(*ref), "vault:") {
			uses = true
		}
	})
	return uses
}

// vaultAddress checks the Vault address and returns its scheme, or the message of the
// first failed check. The messages leave out the address and the parse error.
func vaultAddress(s string) (scheme, msg string) {
	u, err := url.Parse(s)
	switch {
	case err != nil:
		return "", "must be a valid URL"
	case u.Scheme != "http" && u.Scheme != "https":
		return "", "must use http or https"
	case u.Opaque != "":
		return "", "must have // before the host"
	case u.Hostname() == "":
		return "", "must have a host"
	case u.User != nil:
		return "", "must not contain user information"
	case u.EscapedPath() != "" && u.EscapedPath() != "/":
		return "", "must not contain a path"
	case strings.ContainsAny(s, "?#"):
		// url.URL.ForceQuery hides an empty query, so the string is checked.
		return "", "must not contain a query or a fragment"
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", "must have a port from 1 to 65535"
		}
	}
	return u.Scheme, ""
}

// snapshotID is the pattern of storage.snapshot_id, the one of duplicacy.
var snapshotID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// storage checks the storage section. The messages leave out the URL, it may hold a
// password.
func (v *validator) storage() {
	s := v.l.Config.Storage
	switch {
	case s.Name == "":
		v.problem("storage.name", "must not be empty")
	case strings.EqualFold(s.Name, "ssh"):
		v.problem("storage.name", quoted(s.Name)+"is reserved by duplicacy")
	}
	typ := ""
	if v.required("storage.url", s.URL) {
		var msg string
		if typ, msg = storageURL(s.URL); msg != "" {
			v.problem("storage.url", msg)
		}
	}
	if typ == fileStorage {
		v.storageDirs(s.URL)
	}
	if v.required("storage.snapshot_id", s.SnapshotID) &&
		!snapshotID.MatchString(s.SnapshotID) {
		v.problem("storage.snapshot_id",
			quoted(s.SnapshotID)+"must match "+snapshotID.String())
	}
	v.required("storage.password", string(s.Password))
	if s.Threads < 1 {
		v.problem("storage.threads", "must be at least 1")
	}
	v.storageKeys(typ)
}

// storageDirs reports a local storage at the path of the valid storage.url raw that is
// equal to an absolute global.copy_dir, global.state_dir or global.restore_dir, is
// inside it or holds it, with one problem at storage.url per directory in this order:
// a backup would put the storage or the state of the run into the archive, a restore
// would write into the storage.
func (v *validator) storageDirs(raw string) {
	path, _ := localPath(raw)
	g := v.l.Config.Global
	v.nested("storage.url", path, namedDir{"global.copy_dir", g.CopyDir},
		namedDir{"global.state_dir", g.StateDir},
		namedDir{"global.restore_dir", g.RestoreDir})
}

// namedDir is a directory of the configuration with the path of its key.
type namedDir struct{ key, path string }

// nested reports at the path key the directory dir that is equal to an absolute
// directory of others, is inside it or holds it, with one problem per directory in the
// order of others. The paths are compared as in directories; a relative directory of
// others is reported by global and is skipped here.
func (v *validator) nested(key, dir string, others ...namedDir) {
	for _, other := range others {
		if !filepath.IsAbs(other.path) {
			continue
		}
		switch {
		case filepath.Clean(dir) == filepath.Clean(other.path):
			v.problem(key, "must differ from "+other.key)
		case within(other.path, dir):
			v.problem(key, "must not be inside "+other.key)
		case within(dir, other.path):
			v.problem(key, "must not hold "+other.key)
		}
	}
}

// retention is the pattern of an element n:m of prune.keep.
var retention = regexp.MustCompile(`^[0-9]+:[0-9]+$`)

// prune checks the prune section and warns about an exclusive prune. An element of
// prune.keep gets at most one problem: its format, a number out of the range of int,
// its age m below 1 or its age not below the age of the nearest previous element with
// valid format and numbers in int range.
func (v *validator) prune() {
	p := v.l.Config.Prune
	if p.Enabled && len(p.Keep) == 0 {
		v.problem("prune.keep", "must not be empty when prune is enabled")
	}
	previous, hasPrevious := 0, false
	for i, keep := range p.Keep {
		path := fmt.Sprintf("prune.keep[%d]", i)
		if !retention.MatchString(keep) {
			v.problem(path, quoted(keep)+"must have the form n:m")
			continue
		}
		n, m, _ := strings.Cut(keep, ":")
		// duplicacy ignores the error of strconv.Atoi and takes the limit of int.
		_, errN := strconv.Atoi(n)
		age, errM := strconv.Atoi(m)
		switch {
		case errN != nil || errM != nil:
			v.problem(path, quoted(keep)+"is out of range")
			continue
		case age < 1:
			v.problem(path, quoted(keep)+"must have an age m of at least 1")
		case hasPrevious && age >= previous:
			v.problem(path, quoted(keep)+"must have an age m below the previous one")
		}
		previous, hasPrevious = age, true
	}
	if p.Threads < 1 {
		v.problem("prune.threads", "must be at least 1")
	}
	if p.Exclusive {
		v.warning("prune.exclusive", "exclusive prune removes the chunks at once, it is "+
			"safe only when nothing else uses the storage")
	}
}

// Warnings of the expensive levels of the checks of backup.
const (
	chunksWarning = "checking the chunks downloads the chunks that are not verified " +
		"yet, a full pass downloads each chunk of the checked revisions and backup " +
		"makes it only with --accept-large-expensive-downloads"
	filesWarning = "checking the files downloads and restores each file of the new " +
		"revision, backup runs it only with --accept-large-expensive-downloads"
	allWarning = "a test restore of the whole revision downloads all of it, backup " +
		"runs it only with --accept-large-expensive-downloads"
)

// check checks the check section and warns about the expensive levels. The rules of a
// level apply only while check and the level are enabled, when backup runs the level;
// a period *_every that takes every is reported at check.every only.
func (v *validator) check() {
	c := v.l.Config.Check
	switch {
	case c.Every < 0:
		v.problem("check.every", "must not be negative")
	case c.Enabled && c.Every == 0:
		v.problem("check.every", "must be greater than zero when check is enabled")
	}
	if c.Threads < 1 {
		v.problem("check.threads", "must be at least 1")
	}
	if c.ChunksMaxRevisions < 1 {
		v.problem("check.chunks_max_revisions", "must be at least 1")
	}
	if c.Enabled && c.TestRestore {
		v.budget(units.Budget(c.TestRestoreBytes))
		v.period("check.test_restore_every", c.TestRestoreEvery, "test_restore")
	}
	if c.Enabled && c.Chunks {
		v.period("check.chunks_every", c.ChunksEvery, "chunks")
		v.warning("check.chunks", chunksWarning)
	}
	if c.Enabled && c.Files {
		v.period("check.files_every", c.FilesEvery, "files")
		v.warning("check.files", filesWarning)
	}
}

// period reports the period every of the enabled level at path when it is set and is
// not greater than zero.
func (v *validator) period(path string, every Duration, level string) {
	if !v.l.HasValue(path) {
		return
	}
	switch {
	case every < 0:
		v.problem(path, "must not be negative")
	case every == 0:
		v.problem(path, enabledZero(level))
	}
}

// budget reports the budget b of the enabled test restore that selects no data or a
// share above 100%, and warns that -1 restores the whole revision.
func (v *validator) budget(b units.Budget) {
	const path = "check.test_restore_bytes"
	switch {
	case b.Kind == units.BudgetAll:
		v.warning(path, allWarning)
	case b.Value == 0:
		v.problem(path, enabledZero("test_restore"))
	case b.Kind == units.BudgetShare && b.Value > 100*100:
		v.problem(path, "must not exceed 100%")
	}
}

// enabledZero is the problem of a zero value of the enabled level.
func enabledZero(level string) string {
	return "must be greater than zero when check and " + level + " are enabled"
}

// targetName is the pattern of targets[].name and targets[].sources[].id. The names
// become path components under global.copy_dir, so the first character is not . and
// the names . and .. do not pass.
var targetName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// transports are the values of targets[].transport.
var transports = []string{"local", "ssh"}

// authMethods are the values of the elements of targets[].auth.
var authMethods = []string{"agent", "key", "password"}

// localForbidden are the connection fields that a local target does not have.
var localForbidden = []string{"host", "user", "port", "auth", "key", "key_passphrase",
	"password", "known_hosts", "connect_timeout"}

// localSecretFields are the secret fields among localForbidden.
var localSecretFields = []string{"key", "key_passphrase", "password"}

// targets checks the targets and their sources in the order of the schema.
func (v *validator) targets() {
	targets := v.l.Config.Targets
	if len(targets) == 0 {
		v.warning("targets", "no targets configured")
		return
	}
	names := map[string]bool{}
	for i := range targets {
		t := &targets[i]
		path := fmt.Sprintf("targets[%d]", i)
		v.name(path+".name", t.Name, names)
		switch {
		case !v.required(path+".transport", t.Transport):
		case t.Transport == "ssh":
			v.ssh(path, &t.TargetSettings)
		case t.Transport == "local":
			v.local(path)
		default:
			v.problem(path+".transport",
				quoted(t.Transport)+"must be one of "+strings.Join(transports, ", "))
		}
		if len(t.Sources) == 0 {
			v.warning(path, "target "+quoted(t.Name)+"has no sources")
		}
		v.hooks(path+".hooks", t.Hooks)
		// A freeze is set in the hooks of a source only.
		if key := path + ".hooks.freeze"; v.l.HasValue(key) {
			v.keyProblem(key, "freeze is only allowed in source hooks")
		}
		v.sources(i, t.Sources)
	}
}

// name checks the name or the identifier at path by targetName and its uniqueness among
// the values in seen, which it extends. An empty value is reported as required only, a
// repeat at its key on every occurrence after the first.
func (v *validator) name(path, value string, seen map[string]bool) {
	if !v.required(path, value) {
		return
	}
	if !targetName.MatchString(value) {
		v.problem(path, quoted(value)+"must match "+targetName.String())
	}
	if seen[value] {
		v.keyProblem(path, quoted(value)+"is not unique")
	}
	seen[value] = true
}

// ssh checks the connection fields of the ssh target at path. A key or a password
// without its method in auth is allowed, a template may carry it for every target.
func (v *validator) ssh(path string, t *TargetSettings) {
	v.required(path+".host", t.Host)
	if t.Port < 1 || t.Port > 65535 {
		v.problem(path+".port", "must be from 1 to 65535")
	}
	v.required(path+".user", t.User)
	if len(t.Auth) == 0 {
		v.problem(path+".auth", "must not be empty")
	}
	seen := map[string]bool{}
	for j, method := range t.Auth {
		item := fmt.Sprintf("%s.auth[%d]", path, j)
		if !slices.Contains(authMethods, method) {
			v.problem(item, quoted(method)+"must be one of "+strings.Join(authMethods, ", "))
		}
		if seen[method] {
			v.problem(item, quoted(method)+"is not unique")
		}
		seen[method] = true
	}
	if slices.Contains(t.Auth, "key") {
		v.required(path+".key", string(t.Key))
	} else if t.KeyPassphrase != "" {
		// An empty key_passphrase is not set, an explicit null keeps the empty default.
		v.keyProblem(path+".key_passphrase", "must not be set without key in auth")
	}
	if slices.Contains(t.Auth, "password") {
		v.required(path+".password", string(t.Password))
	}
	if v.required(path+".known_hosts", t.KnownHosts) {
		v.absolute(path+".known_hosts", t.KnownHosts)
	}
	if t.ConnectTimeout <= 0 {
		v.problem(path+".connect_timeout", "must be greater than zero")
	}
}

// local reports every connection field that the local target at path has, also through
// <<, at its key. A default or an explicit null is not a value, an empty string is one.
func (v *validator) local(path string) {
	for _, field := range localForbidden {
		if key := path + "." + field; v.l.HasValue(key) {
			v.keyProblem(key, "must not be set for a local target")
		}
	}
}

// sources checks the source identifiers and hooks of target i and adds the problems
// and warnings of their freezer providers and types at the joined paths;
// TargetValidator and TargetWarner get its settings.
func (v *validator) sources(i int, sources []SourceConfig) {
	ids := map[string]bool{}
	target := &v.l.Config.Targets[i].TargetSettings
	for j, s := range sources {
		v.name(fmt.Sprintf("targets[%d].sources[%d].id", i, j), s.SourceID(), ids)
		hooks := fmt.Sprintf("targets[%d].sources[%d].hooks", i, j)
		v.hooks(hooks, s.SourceHooks())
		if h := s.SourceHooks(); h != nil && h.Freeze != nil && h.Freeze.Config != nil {
			v.placed(v.l.placeProblems(hooks+".freeze", h.Freeze.Config.Validate()))
			warnings := typeWarnings(h.Freeze.Config, target)
			v.placedWarnings(v.l.placeProblems(hooks+".freeze", warnings))
		}
		problems := s.Validate()
		if tv, ok := s.(TargetValidator); ok {
			problems = append(problems, tv.ValidateTarget(target)...)
		}
		v.placed(v.l.sourceProblems(i, j, problems))
		v.placedWarnings(v.l.sourceProblems(i, j, typeWarnings(s, target)))
	}
}

// placed adds the problems of a type of a source or of a freezer provider that
// placeProblems has placed, with the file of the configuration.
func (v *validator) placed(problems []Problem) {
	for _, p := range problems {
		p.File = v.l.Path
		v.problems = append(v.problems, p)
	}
}

// placedWarnings adds the warnings of a type of a source or of a freezer provider that
// placeProblems has placed, with the file of the configuration.
func (v *validator) placedWarnings(warnings []Problem) {
	for _, p := range warnings {
		p.File = v.l.Path
		v.warnings = append(v.warnings, p)
	}
}

// secrets checks the syntax of the secret references that no other rule reports: not
// the secret fields of local targets, rejected storage.keys, vault.token with vault:
// and paths with a problem. No prefix gives a warning.
func (v *validator) secrets() {
	skip := v.localSecrets()
	for _, p := range v.problems {
		skip[p.Path] = true
	}
	WalkRefs(v.l.Config, func(path string, ref *secret.Ref) {
		if skip[path] || v.rejected[path] ||
			(path == "vault.token" && strings.HasPrefix(string(*ref), "vault:")) {
			return
		}
		parsed, err := secret.Parse(*ref)
		switch {
		case err != nil:
			v.problem(path, err.Error())
		case !parsed.Prefixed:
			v.warning(path, "value without prefix is treated as plain")
		}
	})
}

// localSecrets returns the paths of the secret fields of the local targets. A target is
// local by its transport, so the fields of a target with an empty or unknown transport
// are not among them.
func (v *validator) localSecrets() map[string]bool {
	paths := map[string]bool{}
	for i, t := range v.l.Config.Targets {
		if t.Transport == "local" {
			for _, field := range localSecretFields {
				paths[fmt.Sprintf("targets[%d].%s", i, field)] = true
			}
		}
	}
	return paths
}
