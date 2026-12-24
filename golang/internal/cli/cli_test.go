package cli

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/units"
)

// lateCancel reports cancellation from the second Err call on, as if the context
// was canceled while the arguments were being parsed.
type lateCancel struct {
	context.Context
	calls int
}

func (c *lateCancel) Err() error {
	c.calls++
	if c.calls > 1 {
		return context.Canceled
	}
	return nil
}

func TestExecute(t *testing.T) {
	type args struct {
		ctx  context.Context
		args []string
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	defaults := Global{
		Config:    project.DefaultConfigPath,
		LogLevel:  slog.LevelInfo,
		LogFormat: logging.FormatText,
	}
	invocation := func(command string) *Invocation {
		return &Invocation{Command: command, Global: defaults}
	}
	moved := &Invocation{Command: "backup", Global: Global{
		Config:      "/srv/main.yaml",
		LogLevel:    slog.LevelDebug,
		LogFormat:   logging.FormatText,
		DryRun:      true,
		LogLevelSet: true,
		DryRunSet:   true,
	}}
	invalid := func(text string) []string {
		return []string{`level=ERROR msg="invalid invocation"`, text,
			`hint="run 'mega-doub --help'"`}
	}
	rootHelp := []string{"Usage:", "mega-doub [command]", "Available Commands:",
		"Initialize the storage", "Repair the storage", "Restore a revision into a directory"}
	tests := []struct {
		name       string
		args       args
		cancel     bool
		want       int
		wantInv    *Invocation
		wantStdout []string
		wantStderr []string
		records    int
	}{
		{name: "long help flag", args: args{args: []string{"--help"}}, wantStdout: rootHelp},
		{name: "short help flag", args: args{args: []string{"-h"}}, wantStdout: rootHelp},
		{name: "help command", args: args{args: []string{"help"}}, wantStdout: rootHelp},
		{
			name:       "help for a command",
			args:       args{args: []string{"help", "config", "validate"}},
			wantStdout: []string{"Usage:", "mega-doub config validate [flags]"},
		},
		{
			name: "help config",
			args: args{args: []string{"help", "config"}},
			wantStdout: []string{
				"Usage:", "mega-doub config [command]",
				"Show the effective configuration of the file without the retry overrides",
			},
		},
		{
			name:       "help flag before a command",
			args:       args{args: []string{"--help", "backup"}},
			wantStdout: []string{"Usage:", "mega-doub backup [flags]"},
		},
		{
			name:       "help flag on the help command",
			args:       args{args: []string{"help", "--help", "backup"}},
			wantStdout: []string{"Usage:", "mega-doub backup [flags]"},
		},
		{
			name:       "help flag after a help topic",
			args:       args{args: []string{"help", "backup", "-h"}},
			wantStdout: []string{"Usage:", "mega-doub backup [flags]"},
		},
		{
			name:       "help before a flag with a value",
			args:       args{args: []string{"--help", "-c", "/srv/main.yaml", "backup"}},
			wantStdout: []string{"Usage:", "mega-doub backup [flags]"},
		},
		{
			name:       "version command",
			args:       args{args: []string{"version"}},
			wantStdout: []string{"mega-doub 1.2.3 (abc123)\n"},
		},
		{
			name:       "version flag",
			args:       args{args: []string{"--version", "-c", "/srv/main.yaml"}},
			wantStdout: []string{"mega-doub 1.2.3 (abc123)\n"},
		},
		{
			name:       "backup",
			args:       args{args: []string{"backup"}},
			want:       model.ExitStorage,
			wantInv:    invocation("backup"),
			wantStderr: []string{"level=INFO msg=handled command=backup"},
			records:    1,
		},
		{
			name:    "prune",
			args:    args{args: []string{"prune"}},
			want:    model.ExitStorage,
			wantInv: invocation("prune"),
			records: 1,
		},
		{
			name:    "init",
			args:    args{args: []string{"init"}},
			want:    model.ExitStorage,
			wantInv: invocation("init"),
			records: 1,
		},
		{
			name: "check with flags",
			args: args{args: []string{"check", "--files", "--chunks"}},
			want: model.ExitStorage,
			wantInv: &Invocation{
				Command: "check",
				Global:  defaults,
				Check:   Check{Files: true, FilesSet: true, Chunks: true, ChunksSet: true},
			},
			records: 1,
		},
		{
			name: "verify with flags",
			args: args{args: []string{"verify", "--revision", "7", "--bytes", "256M"}},
			want: model.ExitStorage,
			wantInv: &Invocation{
				Command: "verify",
				Global:  defaults,
				Verify:  Verify{Revision: 7, Bytes: units.Budget{Value: 256 << 20}, BytesSet: true},
			},
			records: 1,
		},
		{
			name:    "list with revision",
			args:    args{args: []string{"list", "--revision=3"}},
			want:    model.ExitStorage,
			wantInv: &Invocation{Command: "list", Global: defaults, List: List{Revision: 3}},
			records: 1,
		},
		{
			name: "check with all flags",
			args: args{args: []string{"check", "--revision", "7", "--revision=4-6",
				"--id", "web", "--files", "--chunks", "--fossils", "--persist",
				"--threads", "8", "--revision", "5"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "check", Global: defaults, Check: Check{
				Revisions: []int{7, 4, 5, 6, 5}, ID: "web", Files: true, FilesSet: true,
				Chunks: true, ChunksSet: true, Fossils: true, Persist: true, Threads: 8,
				ThreadsSet: true,
			}},
			records: 1,
		},
		{
			name: "check all with the statistics",
			args: args{args: []string{"check", "--all", "--stats", "--tabular"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "check", Global: defaults,
				Check: Check{All: true, Stats: true, Tabular: true}},
			records: 1,
		},
		{
			name: "check with an explicit false flag",
			args: args{args: []string{"check", "--files=false"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "check", Global: defaults,
				Check: Check{FilesSet: true}},
			records: 1,
		},
		{
			name: "check largest revision",
			args: args{args: []string{"check", "--revision", strconv.Itoa(math.MaxInt)}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "check", Global: defaults,
				Check: Check{Revisions: []int{math.MaxInt}}},
			records: 1,
		},
		{
			name: "check range up to the largest revision",
			args: args{args: []string{"check", "--revision",
				strconv.Itoa(math.MaxInt-1) + "-" + strconv.Itoa(math.MaxInt)}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "check", Global: defaults,
				Check: Check{Revisions: []int{math.MaxInt - 1, math.MaxInt}}},
			records: 1,
		},
		{
			name: "repair with resurrect",
			args: args{args: []string{"repair", "--resurrect", "--revision", "3",
				"--threads", "2"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "repair", Global: defaults, Repair: Repair{
				Check:     Check{Revisions: []int{3}, Threads: 2, ThreadsSet: true},
				Resurrect: true,
			}},
			records: 1,
		},
		{
			name: "repair with rewrite and the check flags",
			args: args{args: []string{"repair", "--rewrite", "--all", "--files",
				"--chunks", "--fossils", "--stats", "--tabular", "--persist"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "repair", Global: defaults, Repair: Repair{
				Check: Check{All: true, Files: true, FilesSet: true, Chunks: true,
					ChunksSet: true, Fossils: true, Stats: true, Tabular: true, Persist: true},
				Rewrite: true,
			}},
			records: 1,
		},
		{
			name: "repair with rewrite and an id",
			args: args{args: []string{"repair", "--rewrite", "--id", "db", "--chunks"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "repair", Global: defaults, Repair: Repair{
				Check: Check{ID: "db", Chunks: true, ChunksSet: true}, Rewrite: true,
			}},
			records: 1,
		},
		{
			name: "restore with flags and patterns",
			args: args{args: []string{"restore", "--revision", "5", "--dir", "/srv/restore",
				"--overwrite", "--ignore-owner", "--hash", "--persist", "--threads", "3",
				"--", "++draft", "--b", " c", "+etc/*", "-*"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "restore", Global: defaults, Restore: Restore{
				Revision: 5, Dir: "/srv/restore", Overwrite: true, IgnoreOwner: true,
				Hash: true, Persist: true, Threads: 3, ThreadsSet: true,
				Patterns: []string{"++draft", "--b", " c", "+etc/*", "-*"},
			}},
			records: 1,
		},
		{
			name: "restore with delete and no patterns",
			args: args{args: []string{"restore", "--revision=2", "--delete", "--"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "restore", Global: defaults,
				Restore: Restore{Revision: 2, Delete: true}},
			records: 1,
		},
		{
			name: "verify with the whole revision and a report",
			args: args{args: []string{"verify", "--bytes", "-1", "--report",
				"/srv/report.json"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "verify", Global: defaults, Verify: Verify{
				Bytes: units.Budget{Kind: units.BudgetAll}, BytesSet: true,
				Report: "/srv/report.json",
			}},
			records: 1,
		},
		{
			name: "verify with a share",
			args: args{args: []string{"verify", "--bytes=5%"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "verify", Global: defaults, Verify: Verify{
				Bytes: units.Budget{Kind: units.BudgetShare, Value: 500}, BytesSet: true,
			}},
			records: 1,
		},
		{
			name: "verify with a share of 100%",
			args: args{args: []string{"verify", "--bytes", "100%"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "verify", Global: defaults, Verify: Verify{
				Bytes: units.Budget{Kind: units.BudgetShare, Value: 10000}, BytesSet: true,
			}},
			records: 1,
		},
		{
			name: "list files of a revision",
			args: args{args: []string{"list", "--revision", "3", "--files"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "list", Global: defaults,
				List: List{Revision: 3, Files: true}},
			records: 1,
		},
		{
			name: "backup with the consent flag",
			args: args{args: []string{"backup", "--accept-large-expensive-downloads"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "backup", Global: defaults,
				Backup: Backup{AcceptLargeExpensiveDownloads: true}},
			records: 1,
		},
		{
			name: "restore help",
			args: args{args: []string{"restore", "--help"}},
			wantStdout: []string{"Usage:", "mega-doub restore [flags] [-- pattern...]",
				"--revision", "--dir", "--overwrite", "--delete", "--ignore-owner", "--hash",
				"--persist", "--threads"},
		},
		{
			name: "repair help",
			args: args{args: []string{"help", "repair"}},
			wantStdout: []string{"Usage:", "mega-doub repair [flags]", "--resurrect",
				"--rewrite", "--revision", "--all", "--id", "--files", "--chunks",
				"--fossils", "--stats", "--tabular", "--persist", "--threads"},
		},
		{
			name:       "repair help flag",
			args:       args{args: []string{"repair", "--help"}},
			wantStdout: []string{"Usage:", "mega-doub repair [flags]", "--resurrect"},
		},
		{
			name:       "repair short help flag",
			args:       args{args: []string{"repair", "-h"}},
			wantStdout: []string{"Usage:", "mega-doub repair [flags]", "--rewrite"},
		},
		{
			name: "check help",
			args: args{args: []string{"check", "-h"}},
			wantStdout: []string{"Usage:", "mega-doub check [flags]", "--revision", "--all",
				"--id", "--fossils", "--stats", "--tabular", "--persist", "--threads"},
		},
		{
			name:       "verify help",
			args:       args{args: []string{"verify", "--help"}},
			wantStdout: []string{"Usage:", "mega-doub verify [flags]", "--bytes", "--report"},
		},
		{
			name:       "list help",
			args:       args{args: []string{"list", "--help"}},
			wantStdout: []string{"Usage:", "mega-doub list [flags]", "--files"},
		},
		{
			name: "backup help",
			args: args{args: []string{"backup", "--help"}},
			wantStdout: []string{"Usage:", "mega-doub backup [flags]",
				"--accept-large-expensive-downloads"},
		},
		{
			name:    "config validate",
			args:    args{args: []string{"config", "validate"}},
			want:    model.ExitStorage,
			wantInv: invocation("config validate"),
			records: 1,
		},
		{
			name:    "config show",
			args:    args{args: []string{"config", "show"}},
			want:    model.ExitStorage,
			wantInv: invocation("config show"),
			records: 1,
		},
		{
			name: "global flags before the command",
			args: args{args: []string{
				"--dry-run", "--log-level", "debug", "-c", "/srv/main.yaml", "backup",
			}},
			want:    model.ExitStorage,
			wantInv: moved,
			records: 2,
		},
		{
			name: "global flags after the command",
			args: args{args: []string{
				"backup", "--dry-run", "--log-level=debug", "--config", "/srv/main.yaml",
			}},
			want:    model.ExitStorage,
			wantInv: moved,
			records: 2,
		},
		{
			name: "explicit default values",
			args: args{args: []string{
				"--log-level", "info", "--log-format", "text", "--no-progress", "backup",
			}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "backup", Global: Global{
				Config:        project.DefaultConfigPath,
				LogLevel:      slog.LevelInfo,
				LogFormat:     logging.FormatText,
				NoProgress:    true,
				LogLevelSet:   true,
				LogFormatSet:  true,
				NoProgressSet: true,
			}},
			records: 1,
		},
		{
			name: "json log format",
			args: args{args: []string{"--log-format", "json", "prune"}},
			want: model.ExitStorage,
			wantInv: &Invocation{Command: "prune", Global: Global{
				Config:       project.DefaultConfigPath,
				LogLevel:     slog.LevelInfo,
				LogFormat:    logging.FormatJSON,
				LogFormatSet: true,
			}},
			wantStderr: []string{`"level":"INFO","msg":"handled","command":"prune"}`},
			records:    1,
		},
		{
			name:       "negative verify revision",
			args:       args{args: []string{"verify", "--revision", "-1"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"-1\" for \"--revision\" flag`),
			records:    1,
		},
		{
			name:       "negative list revision",
			args:       args{args: []string{"list", "--revision=-2"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"-2\" for \"--revision\" flag`),
			records:    1,
		},
		{
			name:       "invalid size",
			args:       args{args: []string{"verify", "--bytes", "1.5G"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"1.5G\" for \"--bytes\" flag`),
			records:    1,
		},
		{
			name:       "check revision zero",
			args:       args{args: []string{"check", "--revision", "0"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"0\" for \"--revision\" flag`),
			records:    1,
		},
		{
			name:       "check descending range",
			args:       args{args: []string{"check", "--revision", "5-3"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"5-3\" for \"--revision\" flag`),
			records:    1,
		},
		{
			name:       "check range of one revision",
			args:       args{args: []string{"check", "--revision", "4-4"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"4-4\" for \"--revision\" flag`),
			records:    1,
		},
		{
			name:       "check revision with a plus sign",
			args:       args{args: []string{"check", "--revision", "+3"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"+3\" for \"--revision\" flag`),
			records:    1,
		},
		{
			name:       "repair range end with a plus sign",
			args:       args{args: []string{"repair", "--rewrite", "--revision", "3-+7"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"3-+7\" for \"--revision\" flag`),
			records:    1,
		},
		{
			name:       "check range too long",
			args:       args{args: []string{"check", "--revision", "1-65537"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`a range covers at most 65536 revisions`),
			records:    1,
		},
		{
			name:       "repair zero threads",
			args:       args{args: []string{"repair", "--rewrite", "--threads", "0"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"0\" for \"--threads\" flag`),
			records:    1,
		},
		{
			name:       "check empty id",
			args:       args{args: []string{"check", "--id="}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"\" for \"--id\" flag: must not be empty`),
			records:    1,
		},
		{
			name:       "repair without a repair",
			args:       args{args: []string{"repair", "--revision", "1"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--resurrect or --rewrite is required"`),
			records:    1,
		},
		{
			name:       "check all with an id",
			args:       args{args: []string{"check", "--all", "--id", "other"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--all cannot be used with --id"`),
			records:    1,
		},
		{
			name: "repair statistics with an id",
			args: args{args: []string{"repair", "--resurrect", "--stats", "--id=x"}},
			want: model.ExitConfig,
			wantStderr: invalid(
				`error="--stats and --tabular cannot be used with --revision or --id"`),
			records: 1,
		},
		{
			name: "check table with a revision",
			args: args{args: []string{"check", "--tabular", "--revision=1"}},
			want: model.ExitConfig,
			wantStderr: invalid(
				`error="--stats and --tabular cannot be used with --revision or --id"`),
			records: 1,
		},
		{
			name:       "repair resurrect with files",
			args:       args{args: []string{"repair", "--files", "--resurrect"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--resurrect cannot be used with --files"`),
			records:    1,
		},
		{
			name:       "repair rewrite without a download",
			args:       args{args: []string{"repair", "--rewrite", "--dry-run"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--rewrite requires --files or --chunks"`),
			records:    1,
		},
		{
			name:       "restore without a revision",
			args:       args{args: []string{"restore", "--dir", "/srv/restore"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--revision is required"`),
			records:    1,
		},
		{
			name:       "restore revision zero",
			args:       args{args: []string{"restore", "--revision", "0"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--revision is required"`),
			records:    1,
		},
		{
			name: "restore delete with patterns",
			args: args{args: []string{"restore", "--revision", "1", "--delete", "--",
				"+a"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--delete cannot be used with patterns"`),
			records:    1,
		},
		{
			name: "restore delete with persist",
			args: args{args: []string{"restore", "--revision", "1", "--delete",
				"--persist"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--delete cannot be used with --persist"`),
			records:    1,
		},
		{
			name:       "restore pattern before the dash",
			args:       args{args: []string{"restore", "--revision", "1", "+a"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="pattern \"+a\" must follow --"`),
			records:    1,
		},
		{
			name:       "restore help with a pattern before the dash",
			args:       args{args: []string{"restore", "--help", "+a"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="pattern \"+a\" must follow --"`),
			records:    1,
		},
		{
			name:       "restore empty directory",
			args:       args{args: []string{"restore", "--revision", "1", "--dir", ""}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"\" for \"--dir\" flag: must not be empty`),
			records:    1,
		},
		{
			name:       "verify zero bytes",
			args:       args{args: []string{"verify", "--bytes", "0"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid budget \"0\": must be greater than zero`),
			records:    1,
		},
		{
			name:       "verify zero share",
			args:       args{args: []string{"verify", "--bytes", "0%"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid budget \"0%\": must be greater than zero`),
			records:    1,
		},
		{
			name:       "verify share above 100%",
			args:       args{args: []string{"verify", "--bytes", "100.01%"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid budget \"100.01%\": must not exceed 100%`),
			records:    1,
		},
		{
			name:       "verify empty report",
			args:       args{args: []string{"verify", "--report="}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"\" for \"--report\" flag: must not be empty`),
			records:    1,
		},
		{
			name:       "list files without a revision",
			args:       args{args: []string{"list", "--files"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--files requires --revision"`),
			records:    1,
		},
		{
			name:       "list files of revision zero",
			args:       args{args: []string{"list", "--files", "--revision", "0"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="--files requires --revision"`),
			records:    1,
		},
		{
			name:       "consent flag on prune",
			args:       args{args: []string{"prune", "--accept-large-expensive-downloads"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown flag: --accept-large-expensive-downloads"`),
			records:    1,
		},
		{
			name:       "unknown command",
			args:       args{args: []string{"bogus"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown command \"bogus\" for \"mega-doub\""`),
			records:    1,
		},
		{
			name:       "unknown help topic",
			args:       args{args: []string{"help", "bogus"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown command \"bogus\" for \"mega-doub\""`),
			records:    1,
		},
		{
			name:       "unknown help topic with a help flag",
			args:       args{args: []string{"help", "-h", "bogus"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown command \"bogus\" for \"mega-doub\""`),
			records:    1,
		},
		{
			name: "extra help topic argument with a help flag",
			args: args{args: []string{"help", "backup", "--help", "extra"}},
			want: model.ExitConfig,
			wantStderr: invalid(
				`error="unknown command \"extra\" for \"mega-doub backup\""`),
			records: 1,
		},
		{
			name:       "unknown config command",
			args:       args{args: []string{"config", "bogus"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown command \"bogus\" for \"mega-doub config\""`),
			records:    1,
		},
		{
			name:       "unknown flag",
			args:       args{args: []string{"backup", "--bogus"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown flag: --bogus"`),
			records:    1,
		},
		{
			name:       "extra argument after help",
			args:       args{args: []string{"--help", "extra"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown command \"extra\" for \"mega-doub\""`),
			records:    1,
		},
		{
			name: "extra argument after command help",
			args: args{args: []string{"backup", "-h", "extra"}},
			want: model.ExitConfig,
			wantStderr: invalid(
				`error="unknown command \"extra\" for \"mega-doub backup\""`),
			records: 1,
		},
		{
			name:       "extra argument after version",
			args:       args{args: []string{"--version", "extra"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown command \"extra\" for \"mega-doub\""`),
			records:    1,
		},
		{
			name:       "help with an invalid flag value",
			args:       args{args: []string{"--help", "--log-level", "trace"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"trace\" for \"--log-level\" flag`),
			records:    1,
		},
		{
			name:       "version with an unknown flag",
			args:       args{args: []string{"--version", "--bogus"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown flag: --bogus"`),
			records:    1,
		},
		{
			name:       "version flag after a command",
			args:       args{args: []string{"backup", "--version"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown flag: --version"`),
			records:    1,
		},
		{
			name:       "version flag before a command",
			args:       args{args: []string{"--version", "backup"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="unknown flag: --version"`),
			records:    1,
		},
		{
			name:       "short version flag",
			args:       args{args: []string{"-v"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`unknown shorthand flag: 'v' in -v`),
			records:    1,
		},
		{
			name: "extra argument",
			args: args{args: []string{"backup", "extra"}},
			want: model.ExitConfig,
			wantStderr: invalid(
				`error="unknown command \"extra\" for \"mega-doub backup\""`),
			records: 1,
		},
		{
			name:       "invalid log level",
			args:       args{args: []string{"--log-level", "trace", "backup"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"trace\" for \"--log-level\" flag`),
			records:    1,
		},
		{
			name:       "invalid log format",
			args:       args{args: []string{"backup", "--log-format", "yaml"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`invalid argument \"yaml\" for \"--log-format\" flag`),
			records:    1,
		},
		{
			name:       "no command",
			args:       args{args: []string{}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="command is required"`),
			records:    1,
		},
		{
			name:       "config without a command",
			args:       args{args: []string{"config"}},
			want:       model.ExitConfig,
			wantStderr: invalid(`error="command is required"`),
			records:    1,
		},
		{
			name:       "canceled before a command",
			args:       args{ctx: canceled, args: []string{"backup"}},
			want:       model.ExitInterrupted,
			wantStderr: []string{`level=ERROR msg=interrupted error="context canceled"`},
			records:    1,
		},
		{
			name:       "canceled before help",
			args:       args{ctx: canceled, args: []string{"--help"}},
			want:       model.ExitInterrupted,
			wantStderr: []string{`level=ERROR msg=interrupted error="context canceled"`},
			records:    1,
		},
		{
			name:       "canceled before an invalid flag",
			args:       args{ctx: canceled, args: []string{"backup", "--bogus"}},
			want:       model.ExitInterrupted,
			wantStderr: []string{`level=ERROR msg=interrupted error="context canceled"`},
			records:    1,
		},
		{
			name:       "canceled while parsing an invalid invocation",
			args:       args{ctx: &lateCancel{Context: t.Context()}, args: []string{"bogus"}},
			want:       model.ExitInterrupted,
			wantStderr: []string{`level=ERROR msg=interrupted error="context canceled"`},
			records:    1,
		},
		{
			name:    "canceled during a command",
			args:    args{args: []string{"backup"}},
			cancel:  true,
			want:    model.ExitInterrupted,
			wantInv: invocation("backup"),
			wantStderr: []string{
				"level=INFO msg=handled command=backup",
				`level=ERROR msg=interrupted error="context canceled"`,
			},
			records: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			if tt.args.ctx != nil {
				ctx = tt.args.ctx
			}
			var gotInv *Invocation
			handler := func(_ context.Context, inv Invocation, env Env) int {
				gotInv = &inv
				env.Logger.Debug("handled at debug level")
				env.Logger.Info("handled", "command", inv.Command)
				if tt.cancel {
					stop()
				}
				return model.ExitStorage
			}
			stdout := &bytes.Buffer{}
			stderr := &bytes.Buffer{}
			build := Build{Version: "1.2.3", Commit: "abc123"}
			if got := Execute(ctx, tt.args.args, stdout, stderr, build, handler); got != tt.want {
				t.Errorf("Execute() = %v, want %v", got, tt.want)
			}
			if !reflect.DeepEqual(gotInv, tt.wantInv) {
				t.Errorf("Execute() invocation = %+v, want %+v", gotInv, tt.wantInv)
			}
			gotStdout, gotStderr := stdout.String(), stderr.String()
			if tt.wantStdout == nil && gotStdout != "" {
				t.Errorf("Execute() stdout = %q, want empty", gotStdout)
			}
			for _, sub := range tt.wantStdout {
				if !strings.Contains(gotStdout, sub) {
					t.Errorf("Execute() stdout %q does not contain %q", gotStdout, sub)
				}
			}
			for _, sub := range tt.wantStderr {
				if !strings.Contains(gotStderr, sub) {
					t.Errorf("Execute() stderr %q does not contain %q", gotStderr, sub)
				}
			}
			if strings.Contains(gotStderr, "Usage:") {
				t.Errorf("Execute() stderr %q contains usage", gotStderr)
			}
			if n := strings.Count(gotStderr, "\n"); n != tt.records {
				t.Errorf("Execute() stderr has %d records, want %d: %q", n, tt.records, gotStderr)
			}
		})
	}
}

// TestExecuteBoolFlags gives each boolean flag alone, so a flag bound to the field
// of another flag fails.
func TestExecuteBoolFlags(t *testing.T) {
	tests := []struct {
		args []string
		set  func(v *Invocation)
	}{
		{[]string{"check", "--all"}, func(v *Invocation) { v.Check.All = true }},
		{[]string{"check", "--files"}, func(v *Invocation) {
			v.Check.Files, v.Check.FilesSet = true, true
		}},
		{[]string{"check", "--chunks"}, func(v *Invocation) {
			v.Check.Chunks, v.Check.ChunksSet = true, true
		}},
		{[]string{"check", "--fossils"}, func(v *Invocation) { v.Check.Fossils = true }},
		{[]string{"check", "--stats"}, func(v *Invocation) { v.Check.Stats = true }},
		{[]string{"check", "--tabular"}, func(v *Invocation) { v.Check.Tabular = true }},
		{[]string{"check", "--persist"}, func(v *Invocation) { v.Check.Persist = true }},
		{[]string{"repair", "--resurrect"}, func(v *Invocation) { v.Repair.Resurrect = true }},
		{[]string{"repair", "--rewrite", "--chunks"}, func(v *Invocation) {
			v.Repair.Rewrite = true
			v.Repair.Chunks, v.Repair.ChunksSet = true, true
		}},
		{[]string{"restore", "--overwrite"}, func(v *Invocation) {
			v.Restore.Overwrite = true
		}},
		{[]string{"restore", "--delete"}, func(v *Invocation) { v.Restore.Delete = true }},
		{[]string{"restore", "--ignore-owner"}, func(v *Invocation) {
			v.Restore.IgnoreOwner = true
		}},
		{[]string{"restore", "--hash"}, func(v *Invocation) { v.Restore.Hash = true }},
		{[]string{"restore", "--persist"}, func(v *Invocation) { v.Restore.Persist = true }},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			args := tt.args
			want := Invocation{Command: args[0], Global: Global{
				Config:    project.DefaultConfigPath,
				LogLevel:  slog.LevelInfo,
				LogFormat: logging.FormatText,
			}}
			// restore requires a revision.
			if args[0] == "restore" {
				args = append([]string{"restore", "--revision=1"}, args[1:]...)
				want.Restore.Revision = 1
			}
			tt.set(&want)
			var got *Invocation
			handler := func(_ context.Context, inv Invocation, _ Env) int {
				got = &inv
				return model.ExitStorage
			}
			code := Execute(t.Context(), args, io.Discard, io.Discard, Build{}, handler)
			if code != model.ExitStorage || !reflect.DeepEqual(got, &want) {
				t.Errorf("Execute() = %d, %+v, want %d, %+v", code, got,
					model.ExitStorage, &want)
			}
		})
	}
}
