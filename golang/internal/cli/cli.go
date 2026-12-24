// Package cli declares the command tree and parses arguments into an invocation.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/logging"
	"github.com/megalomania428/mega-doub/pkg/model"
	"github.com/megalomania428/mega-doub/pkg/units"
)

var hint = "run '" + project.Name + " --help'"

var (
	errCommandRequired    = errors.New("command is required")
	errRevisionRequired   = errors.New("--revision is required")
	errFilesRevision      = errors.New("--files requires --revision")
	errRepairAction       = errors.New("--resurrect or --rewrite is required")
	errDeleteWithPatterns = errors.New("--delete cannot be used with patterns")
	errDeleteWithPersist  = errors.New("--delete cannot be used with --persist")
)

// maxRange is the largest number of revisions that one range of --revision covers.
const maxRange = 1 << 16

// Build describes the binary in the version output.
type Build struct {
	Version string
	Commit  string
}

// Global holds the global options and whether each of them was given explicitly.
type Global struct {
	Config        string
	LogLevel      slog.Level
	LogFormat     logging.Format
	NoProgress    bool
	DryRun        bool
	LogLevelSet   bool
	LogFormatSet  bool
	NoProgressSet bool
	DryRunSet     bool
}

// Check holds the flags of the check command and the check flags of repair. Nil
// Revisions, empty ID and zero Threads mean flags not given; FilesSet, ChunksSet and
// ThreadsSet mark explicit flags.
type Check struct {
	Revisions  []int
	All        bool
	ID         string
	Files      bool
	FilesSet   bool
	Chunks     bool
	ChunksSet  bool
	Fossils    bool
	Stats      bool
	Tabular    bool
	Persist    bool
	Threads    int
	ThreadsSet bool
}

// Repair holds the flags of the repair command: the flags of check and the repairs.
type Repair struct {
	Check
	Resurrect bool
	Rewrite   bool
}

// Restore holds the flags of the restore command and the patterns after --. Empty
// Dir and zero Threads mean flags not given; ThreadsSet marks an explicit flag.
type Restore struct {
	Revision    int
	Dir         string
	Overwrite   bool
	Delete      bool
	IgnoreOwner bool
	Hash        bool
	Persist     bool
	Threads     int
	ThreadsSet  bool
	Patterns    []string
}

// Verify holds the flags of the verify command; zero Revision means the latest one
// and empty Report means no report.
type Verify struct {
	Revision int
	Bytes    units.Budget
	BytesSet bool
	Report   string
}

// List holds the flags of the list command; zero Revision means all revisions.
type List struct {
	Revision int
	Files    bool
}

// Backup holds the flags of the backup command.
type Backup struct {
	AcceptLargeExpensiveDownloads bool
}

// ConfigValidate holds the flags of the config validate command.
type ConfigValidate struct {
	Resolve bool
}

// Invocation is a parsed command line. Only the flags of the command are filled.
type Invocation struct {
	// Command is the command path without the binary name, such as "config validate".
	Command        string
	Global         Global
	Check          Check
	Repair         Repair
	Restore        Restore
	Verify         Verify
	List           List
	Backup         Backup
	ConfigValidate ConfigValidate
}

// Env holds the output streams and the logger configured by the global flags.
type Env struct {
	Stdout io.Writer
	Stderr io.Writer
	Logger *slog.Logger
}

// Handler runs a parsed invocation and returns the process exit code.
type Handler func(ctx context.Context, inv Invocation, env Env) int

// Execute parses args, runs handler for a command and returns the process exit code.
// Help and version are printed to stdout, log records are written to stderr.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer, build Build,
	handler Handler) int {
	p := &parser{
		stdout:  stdout,
		stderr:  stderr,
		handler: handler,
		logger:  logging.New(stderr, slog.LevelInfo, logging.FormatText),
		level:   levelValue{name: "info", level: slog.LevelInfo},
		format:  formatValue(logging.FormatText),
	}
	if err := ctx.Err(); err != nil {
		p.logger.Error("interrupted", "error", err)
		return model.ExitInterrupted
	}
	root := p.newRoot(build)
	root.SetArgs(append([]string{}, args...))
	root.SetOut(stdout)
	root.SetErr(stderr)
	err := root.ExecuteContext(ctx)
	if err == nil {
		err = p.err
	}
	// Interruption takes precedence over an invalid invocation.
	if ctxErr := ctx.Err(); ctxErr != nil {
		p.logger.Error("interrupted", "error", ctxErr)
		return model.ExitInterrupted
	}
	if err != nil {
		p.logger.Error("invalid invocation", "error", err.Error(), "hint", hint)
		return model.ExitConfig
	}
	return p.code
}

// parser holds the flag values of one Execute call and its outcome. One command runs
// per call, so commands with the same flags share the values.
type parser struct {
	stdout    io.Writer
	stderr    io.Writer
	handler   Handler
	logger    *slog.Logger
	code      int
	err       error
	version   bool
	global    Global
	level     levelValue
	format    formatValue
	check     Check
	revisions revisionsValue
	id        textValue
	threads   threadsValue
	repair    Repair
	restore   Restore
	revision  revisionValue
	dir       textValue
	bytes     budgetValue
	report    textValue
	list      List
	backup    Backup
	resolve   bool
}

func (p *parser) newRoot(build Build) *cobra.Command {
	line := project.Name + " " + build.Version + " (" + build.Commit + ")\n"
	printVersion := func(cmd *cobra.Command, _ []string) error {
		_, err := io.WriteString(cmd.OutOrStdout(), line)
		return err
	}
	// The version flag is handled here instead of by cobra, so extra arguments
	// after --version are rejected by cobra.NoArgs first.
	root := &cobra.Command{
		Use:   project.Name,
		Short: "Backup utility",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !p.version {
				return errCommandRequired
			}
			return printVersion(cmd, args)
		},
		SilenceUsage:      true,
		SilenceErrors:     true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	root.Flags().BoolVar(&p.version, "version", false, "print the version and exit")
	flags := root.PersistentFlags()
	flags.StringVarP(&p.global.Config, "config", "c", project.DefaultConfigPath,
		"configuration file")
	flags.Var(&p.level, "log-level", "log level: debug, info, warn, error")
	flags.Var(&p.format, "log-format", "log format: text, json")
	flags.BoolVar(&p.global.NoProgress, "no-progress", false, "disable progress output")
	flags.BoolVar(&p.global.DryRun, "dry-run", false, "plan the run without changes")
	validate := p.leaf("validate", "Validate the configuration file")
	validate.Flags().BoolVar(&p.resolve, "resolve", false, "resolve the secret references")
	config := &cobra.Command{
		Use:   "config",
		Short: "Work with the configuration file",
		Args:  cobra.NoArgs,
		RunE:  requireCommand,
	}
	config.AddCommand(validate, p.leaf(
		"show", "Show the effective configuration of the file without the retry overrides",
	))
	root.AddCommand(
		p.leaf("init", "Initialize the storage"),
		p.backupCommand(),
		p.leaf("prune", "Prune old revisions in the storage"),
		p.checkCommand(), p.repairCommand(), p.restoreCommand(),
		p.verifyCommand(), p.listCommand(), config,
		&cobra.Command{
			Use:   "version",
			Short: "Print the version",
			Args:  cobra.NoArgs,
			RunE:  printVersion,
		},
	)
	topic := func(args []string) (*cobra.Command, error) {
		target, rest, err := root.Find(args)
		if err != nil {
			return nil, err
		}
		if len(rest) > 0 {
			return nil, fmt.Errorf("unknown command %q for %q", rest[0], target.CommandPath())
		}
		return target, nil
	}
	// The topic is checked as the positional arguments of help, so it is also
	// rejected when help itself is called with --help.
	helpCmd := &cobra.Command{
		Use:   "help [command]",
		Short: "Help about any command",
		Args: func(_ *cobra.Command, args []string) error {
			_, err := topic(args)
			return err
		},
		RunE: func(_ *cobra.Command, args []string) error {
			target, err := topic(args)
			if err != nil {
				return err
			}
			return target.Help()
		},
	}
	root.SetHelpCommand(helpCmd)
	// cobra prints help before it validates positional arguments, so extra
	// arguments after --help are rejected here and reported by Execute. The
	// help command with --help shows the help of its topic, as without --help.
	help := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if err := cmd.ValidateArgs(cmd.Flags().Args()); err != nil {
			p.err = err
			return
		}
		if cmd == helpCmd {
			cmd, _ = topic(cmd.Flags().Args())
		}
		help(cmd, args)
	})
	// Without these flags registered up front, cobra treats a leading --help or
	// --version as a flag with a value and swallows the next argument.
	root.InitDefaultHelpCmd()
	initHelpFlags(root)
	return root
}

// leaf returns a command without positional arguments that runs the handler.
func (p *parser) leaf(use, short string) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: p.run}
}

func (p *parser) backupCommand() *cobra.Command {
	cmd := p.leaf("backup", "Back up the copy directory to the storage")
	cmd.Flags().BoolVar(&p.backup.AcceptLargeExpensiveDownloads,
		"accept-large-expensive-downloads", false,
		"allow the checks of backup that download large amounts of data")
	return cmd
}

func (p *parser) checkCommand() *cobra.Command {
	cmd := p.leaf("check", "Check the storage integrity")
	p.checkFlags(cmd)
	return cmd
}

func (p *parser) repairCommand() *cobra.Command {
	cmd := p.leaf("repair", "Repair the storage")
	p.checkFlags(cmd)
	flags := cmd.Flags()
	flags.BoolVar(&p.repair.Resurrect, "resurrect", false,
		"turn referenced fossils back into chunks")
	flags.BoolVar(&p.repair.Rewrite, "rewrite", false,
		"rewrite chunks with recoverable corruption")
	return cmd
}

// checkFlags declares the flags that check and repair share.
func (p *parser) checkFlags(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.Var(&p.revisions, "revision",
		"the revision number of the snapshot or a range such as 3-7, repeatable")
	flags.BoolVar(&p.check.All, "all", false, "check snapshots with any id")
	flags.Var(&p.id, "id",
		"check snapshots with the specified id rather than the default one")
	flags.BoolVar(&p.check.Files, "files", false, "verify the integrity of every file")
	flags.BoolVar(&p.check.Chunks, "chunks", false, "verify the integrity of every chunk")
	flags.BoolVar(&p.check.Fossils, "fossils", false,
		"search fossils if a chunk can't be found")
	flags.BoolVar(&p.check.Stats, "stats", false,
		"show deduplication statistics (imply --all and all revisions)")
	flags.BoolVar(&p.check.Tabular, "tabular", false,
		"show tabular usage and deduplication statistics "+
			"(imply --stats, --all, and all revisions)")
	flags.BoolVar(&p.check.Persist, "persist", false,
		"continue processing despite chunk errors, reporting any affected "+
			"(corrupted) files")
	flags.Var(&p.threads, "threads", "number of threads used to verify chunks")
}

func (p *parser) restoreCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "restore [flags] [-- pattern...]",
		Short: "Restore a revision into a directory",
		Args:  patternsAfterDash,
		RunE:  p.run,
	}
	flags := cmd.Flags()
	flags.Var(&p.revision, "revision", "the revision number of the snapshot (required)")
	flags.Var(&p.dir, "dir",
		"directory to restore into, <restore_dir>/<revision> by default")
	flags.BoolVar(&p.restore.Overwrite, "overwrite", false,
		"overwrite existing files in the directory")
	flags.BoolVar(&p.restore.Delete, "delete", false,
		"delete files not in the snapshot")
	flags.BoolVar(&p.restore.IgnoreOwner, "ignore-owner", false,
		"do not set the original uid/gid on restored files")
	flags.BoolVar(&p.restore.Hash, "hash", false,
		"detect file differences by hash (rather than size and timestamp)")
	flags.BoolVar(&p.restore.Persist, "persist", false,
		"continue processing despite chunk errors, reporting any affected files")
	flags.Var(&p.threads, "threads", "number of downloading threads")
	return cmd
}

func (p *parser) verifyCommand() *cobra.Command {
	cmd := p.leaf("verify", "Verify a revision by a test restore")
	flags := cmd.Flags()
	flags.Var(&p.revision, "revision", "revision to verify, 0 for the latest")
	flags.Var(&p.bytes, "bytes",
		"amount of data to restore: a size such as 256M, a share such as 5%, or -1")
	flags.Var(&p.report, "report", "file to write the report in JSON to")
	return cmd
}

func (p *parser) listCommand() *cobra.Command {
	cmd := p.leaf("list", "List revisions in the storage")
	flags := cmd.Flags()
	flags.Var(&p.revision, "revision", "revision to list, 0 for all")
	flags.BoolVar(&p.list.Files, "files", false, "list the files of the revision")
	return cmd
}

// patternsAfterDash accepts positional arguments only after --, as restore patterns.
func patternsAfterDash(cmd *cobra.Command, args []string) error {
	before := cmd.ArgsLenAtDash()
	if before < 0 {
		before = len(args)
	}
	if before > 0 {
		return fmt.Errorf("pattern %q must follow --", args[0])
	}
	return nil
}

func (p *parser) run(cmd *cobra.Command, args []string) error {
	flags := cmd.Flags()
	inv := Invocation{
		Command: strings.TrimPrefix(cmd.CommandPath(), project.Name+" "),
		Global:  p.global,
	}
	inv.Global.LogLevel = p.level.level
	inv.Global.LogFormat = logging.Format(p.format)
	inv.Global.LogLevelSet = flags.Changed("log-level")
	inv.Global.LogFormatSet = flags.Changed("log-format")
	inv.Global.NoProgressSet = flags.Changed("no-progress")
	inv.Global.DryRunSet = flags.Changed("dry-run")
	if err := p.commandFlags(cmd, args, &inv); err != nil {
		return err
	}
	p.logger = logging.New(p.stderr, inv.Global.LogLevel, inv.Global.LogFormat)
	env := Env{Stdout: p.stdout, Stderr: p.stderr, Logger: p.logger}
	p.code = p.handler(cmd.Context(), inv, env)
	return nil
}

// commandFlags fills the flags of the command of inv and checks their combinations.
func (p *parser) commandFlags(cmd *cobra.Command, args []string, inv *Invocation) error {
	flags := cmd.Flags()
	switch inv.Command {
	case "backup":
		inv.Backup = p.backup
	case "check":
		inv.Check = p.checkValues(cmd)
		return checkCombination(Repair{Check: inv.Check})
	case "repair":
		inv.Repair = Repair{Check: p.checkValues(cmd), Resurrect: p.repair.Resurrect,
			Rewrite: p.repair.Rewrite}
		if !inv.Repair.Resurrect && !inv.Repair.Rewrite {
			return errRepairAction
		}
		return checkCombination(inv.Repair)
	case "restore":
		inv.Restore = p.restore
		inv.Restore.Revision = int(p.revision)
		inv.Restore.Dir = string(p.dir)
		inv.Restore.Threads = int(p.threads)
		inv.Restore.ThreadsSet = flags.Changed("threads")
		inv.Restore.Patterns = append([]string(nil), args...)
		if inv.Restore.Revision == 0 {
			return errRevisionRequired
		}
		if inv.Restore.Delete && len(inv.Restore.Patterns) > 0 {
			return errDeleteWithPatterns
		}
		if inv.Restore.Delete && inv.Restore.Persist {
			return errDeleteWithPersist
		}
	case "verify":
		inv.Verify = Verify{Revision: int(p.revision), Bytes: p.bytes.budget,
			BytesSet: flags.Changed("bytes"), Report: string(p.report)}
	case "list":
		inv.List = List{Revision: int(p.revision), Files: p.list.Files}
		if inv.List.Files && inv.List.Revision == 0 {
			return errFilesRevision
		}
	case "config validate":
		inv.ConfigValidate.Resolve = p.resolve
	}
	return nil
}

// checkCombination returns the error of a combination of the flags of check and repair
// that the session rejects too, but only after it opens the storage with the secrets.
func checkCombination(r Repair) error {
	switch {
	case r.All && r.ID != "":
		return errors.New("--all cannot be used with --id")
	case (r.Stats || r.Tabular) && (len(r.Revisions) > 0 || r.ID != ""):
		return errors.New("--stats and --tabular cannot be used with --revision or --id")
	case r.Resurrect && r.Files:
		return errors.New("--resurrect cannot be used with --files")
	case r.Rewrite && !r.Files && !r.Chunks:
		return errors.New("--rewrite requires --files or --chunks")
	}
	return nil
}

// checkValues returns the check flags of check or repair.
func (p *parser) checkValues(cmd *cobra.Command) Check {
	flags := cmd.Flags()
	c := p.check
	c.Revisions = []int(p.revisions)
	c.ID = string(p.id)
	c.FilesSet = flags.Changed("files")
	c.ChunksSet = flags.Changed("chunks")
	c.Threads = int(p.threads)
	c.ThreadsSet = flags.Changed("threads")
	return c
}

func requireCommand(_ *cobra.Command, _ []string) error {
	return errCommandRequired
}

func initHelpFlags(cmd *cobra.Command) {
	cmd.InitDefaultHelpFlag()
	for _, sub := range cmd.Commands() {
		initHelpFlags(sub)
	}
}

// levelValue is the --log-level flag value.
type levelValue struct {
	name  string
	level slog.Level
}

func (v *levelValue) String() string { return v.name }

func (v *levelValue) Type() string { return "string" }

func (v *levelValue) Set(s string) error {
	level, err := logging.ParseLevel(s)
	if err != nil {
		return err
	}
	v.name, v.level = s, level
	return nil
}

// formatValue is the --log-format flag value.
type formatValue logging.Format

func (v *formatValue) String() string { return string(*v) }

func (v *formatValue) Type() string { return "string" }

func (v *formatValue) Set(s string) error {
	format, err := logging.ParseFormat(s)
	if err != nil {
		return err
	}
	*v = formatValue(format)
	return nil
}

// revisionValue is a non-negative --revision flag value.
type revisionValue int

func (v *revisionValue) String() string { return strconv.Itoa(int(*v)) }

func (v *revisionValue) Type() string { return "int" }

func (v *revisionValue) Set(s string) error {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return fmt.Errorf("invalid revision %q: want a non-negative integer", s)
	}
	*v = revisionValue(n)
	return nil
}

// revisionsValue is the repeated --revision flag value of check and repair. Each flag
// adds a positive revision or every revision of an ascending range such as 3-7.
type revisionsValue []int

func (v *revisionsValue) String() string {
	parts := make([]string, len(*v))
	for i, n := range *v {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func (v *revisionsValue) Type() string { return "revision" }

func (v *revisionsValue) Set(s string) error {
	start, end, isRange := strings.Cut(s, "-")
	first, err := strconv.Atoi(start)
	last := first
	if err == nil && isRange {
		last, err = strconv.Atoi(end)
	}
	// strconv.Atoi accepts a leading +, a revision has digits only.
	if err != nil || strings.Contains(s, "+") || first < 1 || isRange && last <= first {
		return fmt.Errorf("invalid revision %q: want a positive integer or an ascending "+
			"range such as 3-7", s)
	}
	if last-first >= maxRange {
		return fmt.Errorf("invalid revision %q: a range covers at most %d revisions",
			s, maxRange)
	}
	// Counting from zero: n <= last never ends when last is math.MaxInt.
	for n := range last - first + 1 {
		*v = append(*v, first+n)
	}
	return nil
}

// threadsValue is a positive --threads flag value.
type threadsValue int

func (v *threadsValue) String() string { return strconv.Itoa(int(*v)) }

func (v *threadsValue) Type() string { return "int" }

func (v *threadsValue) Set(s string) error {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return fmt.Errorf("invalid number of threads %q: want a positive integer", s)
	}
	*v = threadsValue(n)
	return nil
}

// textValue is a string flag value that must not be empty when given.
type textValue string

func (v *textValue) String() string { return string(*v) }

func (v *textValue) Type() string { return "string" }

func (v *textValue) Set(s string) error {
	if s == "" {
		return errors.New("must not be empty")
	}
	*v = textValue(s)
	return nil
}

// budgetValue is the --bytes flag value parsed with units.ParseBudget. A zero budget
// and a share above 100% are rejected, as in the configuration.
type budgetValue struct {
	text   string
	budget units.Budget
}

func (v *budgetValue) String() string { return v.text }

func (v *budgetValue) Type() string { return "budget" }

func (v *budgetValue) Set(s string) error {
	budget, err := units.ParseBudget(s)
	if err != nil {
		return err
	}
	if budget.Kind != units.BudgetAll && budget.Value == 0 {
		return fmt.Errorf("invalid budget %q: must be greater than zero", s)
	}
	if budget.Kind == units.BudgetShare && budget.Value > 100*100 {
		return fmt.Errorf("invalid budget %q: must not exceed 100%%", s)
	}
	v.text, v.budget = s, budget
	return nil
}
