// cspell:ignore duplicacy

package command

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// sshStub is the local transport of the ssh kind: the hooks of an ssh target run on
// this host and get the variables of mega-doub through Cmd.Env.
type sshStub struct {
	*transport.Local
}

// Kind implements transport.Transport.
func (sshStub) Kind() string {
	return transport.KindSSH
}

// journal is a file that the hooks, the sources and the openings of the session of a
// test append their events to, one per line, so that their order shows.
type journal struct {
	path string
}

// newJournal returns the journal in a new temporary directory and skips the test
// without sh in PATH, or fails it in GitHub Actions.
func newJournal(t *testing.T) *journal {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("sh is not in PATH: %v", err)
		}
		t.Skipf("sh is not in PATH: %v", err)
	}
	return &journal{path: filepath.Join(t.TempDir(), "journal")}
}

// add appends the event; a failed write shows as a missing event.
func (j *journal) add(event string) {
	f, err := os.OpenFile(j.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(event + "\n")
	_ = f.Close()
}

// take returns the events so far and empties the journal.
func (j *journal) take(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(j.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(j.path); err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// script writes an executable sh script that adds the event <phase>
// <target>/<source> and then runs extra, and returns its path.
func (j *journal) script(t *testing.T, extra string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook")
	body := "#!/bin/sh\n" +
		`echo "$MEGA_DOUB_PHASE $MEGA_DOUB_TARGET/$MEGA_DOUB_SOURCE" >> '` + j.path +
		"'\n" + extra + "\n"
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// record makes every opening of the session add the event open until the end of the
// test.
func (j *journal) record(t *testing.T) {
	t.Helper()
	saved := openSession
	t.Cleanup(func() { openSession = saved })
	openSession = func(ctx context.Context, opts ...dup.SessionOption) (*dup.Session,
		error) {
		j.add("open")
		return saved(ctx, opts...)
	}
}

// buildTransport returns sshStub for an ssh target and the local transport otherwise.
func (j *journal) buildTransport(_ context.Context, t config.TargetSettings,
	_ TransportOptions) (transport.Transport, error) {
	if t.Transport == transport.KindSSH {
		return sshStub{Local: transport.NewLocal()}, nil
	}
	return transport.NewLocal(), nil
}

// build builds the source of cfg with source.Build, so that its run adds the event
// work <id> when it ends.
func (j *journal) build(cfg config.SourceConfig) (source.Source, error) {
	s, err := source.Build(cfg)
	if err != nil {
		return nil, err
	}
	return journalSource{Source: s, j: j}, nil
}

// deps returns the dependencies with the transports and the sources of the journal.
func (j *journal) deps() Deps {
	return Deps{NewTransport: j.buildTransport, NewSource: j.build}
}

// journalSource is a source whose run adds an event.
type journalSource struct {
	source.Source
	j *journal
}

// Run runs the source and then adds the event work <id>.
func (s journalSource) Run(ctx context.Context, rt *source.Runtime,
	dst string) (*source.Report, error) {
	report, err := s.Source.Run(ctx, rt, dst)
	s.j.add("work " + s.ID())
	return report, err
}

// flowHooks returns the hooks pre and post with the scripts pre and post as a YAML flow
// mapping, a hook with an empty script left out.
func flowHooks(pre, post string) string {
	var hooks []string
	if pre != "" {
		hooks = append(hooks, "pre: {command: ["+strconv.Quote(pre)+"]}")
	}
	if post != "" {
		hooks = append(hooks, "post: {command: ["+strconv.Quote(post)+"]}")
	}
	return "{" + strings.Join(hooks, ", ") + "}"
}

// targetSSH returns the section targets with the ssh target db, its hooks written as a
// flow mapping, none when empty, and its sources written as a flow sequence.
func targetSSH(hooks, sources string) string {
	target := "targets:\n  - name: db\n    transport: ssh\n    host: db.example.invalid\n" +
		"    user: root\n    known_hosts: /etc/ssh/ssh_known_hosts\n"
	if hooks != "" {
		target += "    hooks: " + hooks + "\n"
	}
	return target + "    sources: " + sources + "\n"
}

// findRecords reports the first pattern that no record after the match of the previous
// pattern matches.
func findRecords(t *testing.T, records, patterns []string) {
	t.Helper()
	next := 0
	for _, pattern := range patterns {
		re := regexp.MustCompile("^" + pattern + "$")
		for next < len(records) && !re.MatchString(records[next]) {
			next++
		}
		if next == len(records) {
			t.Errorf("cli.Execute() records %q, want a match for %q after the previous one",
				records, re)
			return
		}
		next++
	}
}

// failedOnce checks that the records hold one record target failed and that text occurs
// in it once.
func failedOnce(t *testing.T, records []string, text string) {
	t.Helper()
	var failed []string
	for _, r := range records {
		if strings.Contains(r, `msg="target failed"`) {
			failed = append(failed, r)
		}
	}
	if len(failed) != 1 || strings.Count(failed[0], text) != 1 {
		t.Errorf("cli.Execute() records target failed %q, want one with %q once", failed,
			text)
	}
}

func Test_handle_backupHooks(t *testing.T) {
	tests := []struct {
		name string
		// global holds the extra lines of global.
		global string
		// targets returns the section targets with the scripts of j.
		targets func(t *testing.T, j *journal) string
		want    int
		// wantEvents are the events of the journal.
		wantEvents []string
		// wantRecords returns the patterns of some records in their order, the records of
		// the bridge of duplicacy left out.
		wantRecords func(t *testing.T, s *initSetup) []string
	}{
		{
			name: "order of the hooks of a target and of its source",
			targets: func(t *testing.T, j *journal) string {
				h := j.script(t, "")
				return targetSSH(flowHooks(h, h),
					"[{type: test, id: data, path: /srv/data, hooks: "+flowHooks(h, h)+"}]")
			},
			want: model.ExitOK,
			wantEvents: []string{"open", "pre db/", "pre db/data", "work data",
				"post db/data", "post db/", "open"},
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{collectionStarted, sourceCompleted("db", "data"),
					collectionCompleted(1, 0, 0, 0), s.backupRecord(t, 1)}
			},
		},
		{
			name: "variable of the target in a hook of its source",
			targets: func(t *testing.T, j *journal) string {
				set := j.script(t, "echo '::mega-doub::set DB_LSN=fake-lsn'")
				use := j.script(t, `echo "lsn $DB_LSN" >> '`+j.path+"'")
				return targetSSH(flowHooks(set, j.script(t, "")),
					"[{type: test, id: data, path: /srv/data, hooks: "+flowHooks(use, "")+"}]")
			},
			want: model.ExitOK,
			wantEvents: []string{"open", "pre db/", "pre db/data", "lsn fake-lsn",
				"work data", "post db/", "open"},
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{collectionStarted, collectionCompleted(1, 0, 0, 0),
					s.backupRecord(t, 1)}
			},
		},
		{
			name: "skip from pre of a source",
			targets: func(t *testing.T, j *journal) string {
				skip := j.script(t, "echo '::mega-doub::skip fake-maintenance'")
				return targetLocal("[{type: test, id: data, path: /srv/data, hooks: " +
					flowHooks(skip, j.script(t, "")) + "}]")
			},
			want:       model.ExitOK,
			wantEvents: []string{"open", "pre local/data", "post local/data", "open"},
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{collectionStarted,
					`level=WARN msg="source skipped" target=local source=data ` +
						`reason=fake-maintenance`,
					collectionCompleted(1, 0, 1, 0), s.backupRecord(t, 1)}
			},
		},
		{
			name:   "failed pre of a source",
			global: "  parallel_sources: 1\n",
			targets: func(t *testing.T, j *journal) string {
				return targetLocal("[{type: test, id: bad, path: /srv/bad, hooks: " +
					flowHooks(j.script(t, "exit 1"), j.script(t, "")) +
					"}, {type: test, id: data, path: /srv/data}]")
			},
			want: model.ExitSource,
			wantEvents: []string{"open", "pre local/bad", "post local/bad", "work data",
				"open"},
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{collectionStarted,
					`level=ERROR msg="source failed" target=local source=bad error=.+`,
					sourceCompleted("local", "data"), collectionCompleted(2, 1, 0, 0),
					s.backupRecord(t, 1)}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.global = tt.global
			s.fill(t)
			s.initialize(t)
			j := newJournal(t)
			j.record(t)
			path := s.writeTargets(t, tt.targets(t, j))
			got, stdout, stderr := execute(t, j.deps(), "backup", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			findRecords(t, storageRecords(stderr), tt.wantRecords(t, s))
			checkOutput(t, stdout, stderr)
			if events := j.take(t); !reflect.DeepEqual(events, tt.wantEvents) {
				t.Errorf("events = %q, want %q", events, tt.wantEvents)
			}
			exist(t, filepath.Join(s.storage, "snapshots", "init-main", "1"))
			exist(t, filepath.Join(s.stateDir, "hooks"))
			hooksDir := filepath.Join(s.stateDir, "hooks")
			err := filepath.WalkDir(hooksDir, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					t.Errorf("cli.Execute() left the marker %s", p)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func Test_handle_backupHooksRecovery(t *testing.T) {
	const recoveryFailed = `level=ERROR msg="marker recovery failed" target=db ` +
		`marker=(?:"[^"]+"|\S+) error=.+`
	tests := []struct {
		name string
		// first tells that a first backup leaves the marker of the target db: its post
		// fails without the file flag, when the freeze window of the target ends early,
		// and the record target failed holds the error once.
		first bool
		// prepare prepares the setup before the checked backup; nil – nothing.
		prepare func(t *testing.T, s *initSetup, flag string)
		// noTargets runs the checked backup without the section targets.
		noTargets bool
		want      int
		// wantEvents are the events of the journal of the checked backup.
		wantEvents []string
		// wantRecords returns the patterns of some records of the checked backup in their
		// order, the records of the bridge of duplicacy left out.
		wantRecords func(t *testing.T, s *initSetup) []string
		// wantRevision tells that the checked backup has created the revision 2.
		wantRevision bool
	}{
		{
			name:  "marker of a killed run recovered before the collection",
			first: true,
			prepare: func(t *testing.T, _ *initSetup, flag string) {
				writeFiles(t, map[string]string{flag: "fake-flag\n"})
			},
			want: model.ExitOK,
			wantEvents: []string{"recovery db/", "open", "pre db/", "work data",
				"post db/", "open"},
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{
					`level=WARN msg="marker recovered" target=db marker=(?:"[^"]+"|\S+)`,
					collectionStarted, sourceCompleted("db", "data"),
					collectionCompleted(1, 0, 0, 0), s.backupRecord(t, 2)}
			},
			wantRevision: true,
		},
		{
			name:       "marker not recovered",
			first:      true,
			want:       model.ExitSource,
			wantEvents: []string{"recovery db/", "open", "open"},
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{recoveryFailed, collectionStarted,
					`level=ERROR msg="target failed" target=db ` +
						`error="post of a previous run is not recovered"`,
					collectionCompleted(1, 1, 0, 0), s.backupRecord(t, 2)}
			},
			wantRevision: true,
		},
		{
			name:       "marker of a target that the configuration does not have",
			first:      true,
			noTargets:  true,
			want:       model.ExitSource,
			wantEvents: []string{"open"},
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{noTargets, `level=ERROR msg="marker recovery failed" ` +
					`target=db marker=(?:"[^"]+"|\S+) error="unknown target"`, s.backupRecord(t, 2)}
			},
			wantRevision: true,
		},
		{
			name: "directory of the markers that can not be read",
			prepare: func(t *testing.T, s *initSetup, _ string) {
				writeFiles(t, map[string]string{filepath.Join(s.stateDir, "hooks"): "x\n"})
			},
			want: model.ExitStorage,
			wantRecords: func(*testing.T, *initSetup) []string {
				return []string{`level=ERROR msg="freezer recovery failed" ` +
					`error=".*not a directory"`}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			s.fill(t)
			s.initialize(t)
			j := newJournal(t)
			j.record(t)
			flag := filepath.Join(s.dir, "flag")
			post := j.script(t, "[ -e '"+flag+"' ] || exit 1")
			targets := targetSSH(flowHooks(j.script(t, ""), post),
				"[{type: test, id: data, path: /srv/data}]")
			path := s.writeTargets(t, targets)
			if tt.first {
				code, _, stderr := execute(t, j.deps(), "backup", "-c", path)
				if code != 1 {
					t.Fatalf("first backup = %d, want 1: %s", code, stderr)
				}
				failedOnce(t, storageRecords(stderr), "exit code 1")
			}
			if tt.prepare != nil {
				tt.prepare(t, s, flag)
			}
			if tt.noTargets {
				path = s.writeTargets(t, "")
			}
			j.take(t)
			got, stdout, stderr := execute(t, j.deps(), "backup", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			findRecords(t, storageRecords(stderr), tt.wantRecords(t, s))
			checkOutput(t, stdout, stderr)
			if events := j.take(t); !reflect.DeepEqual(events, tt.wantEvents) {
				t.Errorf("events = %q, want %q", events, tt.wantEvents)
			}
			revision := filepath.Join(s.storage, "snapshots", "init-main", "2")
			if tt.wantRevision {
				exist(t, revision)
			} else {
				notExist(t, revision)
			}
		})
	}
}
