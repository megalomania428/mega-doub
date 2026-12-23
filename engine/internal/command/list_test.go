// cspell:ignore doub duplicacy

package command

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/model"
)

// listTime is the pattern of a time in the output of list.
const listTime = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(Z|[+-]\d{2}:\d{2})`

// listHeader is the pattern of the header of the table of the revisions of list.
const listHeader = `REVISION +TIME +TAG +FILES +BYTES\n`

// listLine returns the pattern of the line of a revision of a setup with the default
// storage.tag, the name of the project, in the table of the revisions of list.
func listLine(revision int) string {
	return strconv.Itoa(revision) + ` +` + listTime + ` +` + regexp.QuoteMeta(project.Name) +
		` +2 +19\n`
}

// listRecord returns the pattern of the record command of list on the setup with the
// revision and the flag --files.
func (s *initSetup) listRecord(t *testing.T, revision int, files bool) string {
	t.Helper()
	return strings.Replace(commandRecord(t, filepath.Join(s.dir, "init.yaml")),
		"command=init", "command=list", 1) + " revision=" + strconv.Itoa(revision) +
		" files=" + strconv.FormatBool(files)
}

// backedUp initializes the storage of the setup, makes the revisions of the file of fill
// and returns the path of the configuration.
func (s *initSetup) backedUp(t *testing.T, revisions int) string {
	t.Helper()
	s.fill(t)
	s.initialize(t)
	for range revisions {
		s.succeed(t, "backup")
	}
	return s.write(t)
}

func Test_handle_list(t *testing.T) {
	type args struct {
		// flags are the flags of list after the configuration.
		flags []string
	}
	tests := []struct {
		name string
		args args
		// prepare prepares the setup and returns the path of the configuration of list.
		prepare func(t *testing.T, s *initSetup) string
		want    int
		// wantStdout is the pattern of the whole stdout; empty – no output.
		wantStdout string
		// wantRecords returns the patterns of all the records, the records of the bridge of
		// duplicacy left out.
		wantRecords func(t *testing.T, s *initSetup) []string
	}{
		{
			name:       "revisions",
			prepare:    func(t *testing.T, s *initSetup) string { return s.backedUp(t, 2) },
			want:       model.ExitOK,
			wantStdout: listHeader + listLine(1) + listLine(2),
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 0, false)}
			},
		},
		{
			name:       "one revision",
			args:       args{flags: []string{"--revision", "2"}},
			prepare:    func(t *testing.T, s *initSetup) string { return s.backedUp(t, 2) },
			want:       model.ExitOK,
			wantStdout: listHeader + listLine(2),
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 2, false)}
			},
		},
		{
			name:    "files of a revision",
			args:    args{flags: []string{"--revision", "1", "--files"}},
			prepare: func(t *testing.T, s *initSetup) string { return s.backedUp(t, 1) },
			want:    model.ExitOK,
			wantStdout: `MODE +SIZE +TIME +PATH\n(.*\n)*-rw------- +10 +` + listTime +
				` +a\.txt\n(.*\n)*`,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 1, true)}
			},
		},
		{
			name: "directory and link of a revision",
			args: args{flags: []string{"--revision", "1", "--files"}},
			prepare: func(t *testing.T, s *initSetup) string {
				s.fill(t)
				sub := filepath.Join(s.copyDir, "sub")
				if err := os.MkdirAll(sub, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFiles(t, map[string]string{filepath.Join(sub, "b.txt"): "b\n"})
				if err := os.Symlink("../a.txt", filepath.Join(sub, "link")); err != nil {
					t.Fatal(err)
				}
				return s.backedUp(t, 1)
			},
			want: model.ExitOK,
			wantStdout: `MODE +SIZE +TIME +PATH\n(.*\n)*-rw------- +10 +` + listTime +
				` +a\.txt\n(.*\n)*d\S+ +\d+ +` + listTime + ` +sub/\n` +
				`(.*\n)*-rw------- +2 +` + listTime + ` +sub/b\.txt\n` +
				`(.*\n)*L\S+ +\d+ +` + listTime + ` +sub/link\n(.*\n)*`,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 1, true)}
			},
		},
		{
			name: "no revisions",
			prepare: func(t *testing.T, s *initSetup) string {
				s.initialize(t)
				return s.write(t)
			},
			want: model.ExitStorage,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 0, false),
					`level=ERROR msg="no revisions" instance=init storage=` +
						slogValue(t, s.storage) + ` snapshot_id=init-main`}
			},
		},
		{
			name:    "storage that is not initialized",
			prepare: func(t *testing.T, s *initSetup) string { return s.write(t) },
			want:    model.ExitStorage,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 0, false),
					s.notInitializedRecord(t)}
			},
		},
		{
			name:    "revision that the storage lacks",
			args:    args{flags: []string{"--revision", "5"}},
			prepare: func(t *testing.T, s *initSetup) string { return s.backedUp(t, 1) },
			want:    model.ExitConfig,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 5, false),
					`level=ERROR msg="revision not found" operation=list ` +
						`error="revision is not found: 5"`}
			},
		},
		{
			name:    "files of a revision that the storage lacks",
			args:    args{flags: []string{"--revision", "5", "--files"}},
			prepare: func(t *testing.T, s *initSetup) string { return s.backedUp(t, 1) },
			want:    model.ExitConfig,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 5, true),
					`level=ERROR msg="revision not found" operation=list id=\S+ ` +
						`error=".*revision 5 is not found.*"`}
			},
		},
		{
			name: "run lock held by another run",
			prepare: func(t *testing.T, s *initSetup) string {
				path := s.backedUp(t, 1)
				s.hold(t)
				return path
			},
			want:       model.ExitOK,
			wantStdout: listHeader + listLine(1),
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 0, false)}
			},
		},
		{
			name: "tag with control characters",
			prepare: func(t *testing.T, s *initSetup) string {
				s.keys = "  tag: \"night\\tly\\n\"\n"
				return s.backedUp(t, 1)
			},
			want:       model.ExitOK,
			wantStdout: listHeader + `1 +` + listTime + ` +"night\\tly\\n" +2 +19\n`,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 0, false)}
			},
		},
		{
			name: "paths with control characters",
			args: args{flags: []string{"--revision", "1", "--files"}},
			prepare: func(t *testing.T, s *initSetup) string {
				s.fill(t)
				writeFiles(t, map[string]string{
					filepath.Join(s.copyDir, "b\tc.txt"): "fake-data\n",
					filepath.Join(s.copyDir, "d\ne.txt"): "fake-data\n",
				})
				return s.backedUp(t, 1)
			},
			want: model.ExitOK,
			wantStdout: `MODE +SIZE +TIME +PATH\n(.*\n)*-rw------- +10 +` + listTime +
				` +a\.txt\n(.*\n)*-rw------- +10 +` + listTime + ` +"b\\tc\.txt"\n` +
				`(.*\n)*-rw------- +10 +` + listTime + ` +"d\\ne\.txt"\n(.*\n)*`,
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 1, true)}
			},
		},
		{
			name: "unavailable Vault of a source",
			prepare: func(t *testing.T, s *initSetup) string {
				s.backedUp(t, 1)
				// The closed server refuses the connections at its address.
				srv := httptest.NewServer(http.NotFoundHandler())
				srv.Close()
				t.Setenv("MEGA_DOUB_LIST_VAULT_TOKEN", "fake-list-vault-token")
				return s.writeTargets(t, "vault:\n  address: "+
					strconv.Quote(strings.Replace(srv.URL, "http://", "https://", 1))+"\n"+
					"  token: 'env:MEGA_DOUB_LIST_VAULT_TOKEN'\n"+
					"targets:\n  - name: local\n    transport: local\n"+
					"    sources: [{type: test, id: data, path: /srv/data,\n"+
					"      token: 'vault:depot/mega-doub/list/token'}]\n")
			},
			want:       model.ExitOK,
			wantStdout: listHeader + listLine(1),
			wantRecords: func(t *testing.T, s *initSetup) []string {
				return []string{resolvedOne, s.listRecord(t, 0, false)}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			path := tt.prepare(t, s)
			args := append([]string{"list", "-c", path}, tt.args.flags...)
			got, stdout, stderr := execute(t, Deps{}, args...)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v; stderr = %q", got, tt.want, stderr)
			}
			checkOutput(t, stdout, stderr)
			if tt.wantStdout == "" && stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			if tt.wantStdout != "" &&
				!regexp.MustCompile(`^`+tt.wantStdout+`$`).MatchString(stdout) {
				t.Errorf("cli.Execute() stdout = %q, want a match for %q", stdout,
					tt.wantStdout)
			}
			if tt.wantStdout != "" && stdout != "" {
				checkListColumns(t, stdout)
			}
			matchRecords(t, storageRecords(stderr), tt.wantRecords(t, s))
		})
	}
}

// checkListColumns checks the column starts and the minimum gap in the ASCII fixtures.
// The last field may contain spaces.
func checkListColumns(t *testing.T, stdout string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	header := lines[0]
	fields := strings.Fields(header)
	if len(fields) < 2 {
		t.Fatalf("no columns in %q", header)
	}
	for _, line := range lines {
		start := 0
		for _, field := range fields[1:] {
			next := strings.Index(header, field)
			if next <= start || next >= len(line) || line[next] == ' ' ||
				!strings.HasSuffix(line[start:next], "  ") ||
				strings.Contains(strings.TrimRight(line[start:next], " "), " ") {
				t.Errorf("column %s is not aligned in %q under %q", field, line, header)
				break
			}
			start = next
		}
	}
}

// cancelListOutput cancels the command during the first write to the destination.
type cancelListOutput struct {
	cancel context.CancelFunc
	writes int
}

func (w *cancelListOutput) Write(p []byte) (int, error) {
	w.writes++
	w.cancel()
	return len(p), nil
}

func Test_writeTable_cancel(t *testing.T) {
	tests := []struct {
		name       string
		before     bool
		wantWrites int
	}{
		{name: "before output", before: true},
		{name: "during flush", wantWrites: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.before {
				cancel()
			}
			out := &cancelListOutput{cancel: cancel}
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			rows := make([][]string, 512)
			for i := range rows {
				rows[i] = []string{"10", "sub/directory/file.txt"}
			}
			got := writeTable(ctx, logger, out, []string{"SIZE", "PATH"}, rows)
			if got != model.ExitInterrupted || out.writes != tt.wantWrites || logs.Len() != 0 {
				t.Errorf("writeTable() = %d, %d writes, logs %q; want 4, %d writes, no logs",
					got, out.writes, logs.String(), tt.wantWrites)
			}
		})
	}
}

func Test_handle_listOutput(t *testing.T) {
	tests := []struct {
		name string
		// flags are the flags of list after the configuration.
		flags []string
		files bool
	}{
		{name: "revisions"},
		{name: "files of a revision", flags: []string{"--revision", "1", "--files"},
			files: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			args := append([]string{"list", "-c", s.backedUp(t, 1)}, tt.flags...)
			stderr := &bytes.Buffer{}
			if got := cli.Execute(t.Context(), args, failingWriter{}, stderr, cli.Build{},
				New(Deps{})); got != model.ExitConfig {
				t.Errorf("cli.Execute() = %v, want %v; stderr = %q", got, model.ExitConfig,
					stderr)
			}
			revision := 0
			if tt.files {
				revision = 1
			}
			matchRecords(t, storageRecords(stderr.String()), []string{resolvedOne,
				s.listRecord(t, revision, tt.files),
				`level=ERROR msg="output write failed" error="stdout is closed"`})
		})
	}
}
