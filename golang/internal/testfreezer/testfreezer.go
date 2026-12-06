// cspell:ignore testfreezer

// Package testfreezer registers the freezer provider test. Only test files import it, so
// the registry of the binary has no such provider.
//
// Every call of Freeze and Thaw appends one line to the journal JournalName in the
// directory of the result after the call ends and logs the record "test freezer call"
// with the line in the field call. The lines are:
//   - freeze ok, freeze failed, freeze canceled; when the journal fails in a Freeze that
//     would be ok, Freeze returns the error and the log says freeze failed;
//   - thaw ok, thaw failed;
//   - thaw canceled for the first Thaw that the end of its context interrupted in the
//     pause or in the writing of the result file, the source is released;
//   - thaw repeat for a Thaw after a Thaw;
//   - thaw idle for a Thaw after a failed Freeze or without a Freeze.
package testfreezer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// Provider is the name of the freezer provider.
const Provider = "test"

// JournalName is the name of the journal of the calls in the directory of the result.
const JournalName = "testfreezer.journal"

// Config is the configuration of the provider.
type Config struct {
	config.FreezerBase `yaml:",inline"`
	// FailFreeze is the text of the error of Freeze.
	FailFreeze string `yaml:"fail_freeze,omitempty"`
	// FailThaw is the text of the error of Thaw.
	FailThaw string `yaml:"fail_thaw,omitempty"`
	// PauseFreeze is the pause of Freeze; the end of its context ends it.
	PauseFreeze config.Duration `yaml:"pause_freeze,omitempty"`
	// PauseThaw is the pause of Thaw; the end of its context ends it.
	PauseThaw config.Duration `yaml:"pause_thaw,omitempty"`
	// File is the name of the result file in the directory of the result; Freeze
	// removes it, Thaw writes the label to it. Without File there is no result file.
	File string `yaml:"file,omitempty"`
	// Token is a secret reference that only the tests of the configuration use.
	Token secret.Ref `yaml:"token,omitempty"`
}

// Validate reports a file that is not a name in the directory of the result or is the
// journal and a negative pause.
func (c Config) Validate() []config.Problem {
	var problems []config.Problem
	if c.File != "" && (strings.Contains(c.File, "/") || c.File == "." ||
		c.File == "..") {
		problems = append(problems, config.Problem{Path: "file",
			Message: "file must be a name in the directory of the result"})
	}
	if strings.EqualFold(c.File, JournalName) {
		problems = append(problems, config.Problem{Path: "file",
			Message: "file must not be the journal " + JournalName})
	}
	if c.PauseFreeze < 0 {
		problems = append(problems, config.Problem{Path: "pause_freeze",
			Message: "pause_freeze must not be negative"})
	}
	if c.PauseThaw < 0 {
		problems = append(problems, config.Problem{Path: "pause_thaw",
			Message: "pause_thaw must not be negative"})
	}
	return problems
}

var once sync.Once

// Register registers the provider in the configuration and in the freezer registry;
// the calls after the first one do nothing, both registries panic on a repeated name.
func Register() {
	once.Do(func() {
		config.RegisterFreezer(Provider, decode)
		hook.Register(Provider, build)
	})
}

// ReadJournal returns the lines of the journal in dir; without the journal it returns
// no lines and no error.
func ReadJournal(dir string) ([]string, error) {
	file, err := os.Open(filepath.Join(dir, JournalName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = file.Close()
	}()
	var lines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines, scanner.Err()
}

// decode builds the configuration from its node with the options of the loader.
func decode(node *yaml.Node, opts ...yaml.Option) (config.FreezerConfig, error) {
	var c Config
	if err := node.Load(&c, opts...); err != nil {
		return nil, err
	}
	return c, nil
}

// build makes the freezer of a configuration that decode returned; it requires the
// configuration and the directory of the result.
func build(opts ...hook.FreezerOption) (hook.Freezer, error) {
	p := hook.NewFreezerParams(opts...)
	cfg, ok := p.Config.(Config)
	if !ok {
		return nil, fmt.Errorf("test: unexpected configuration type %T", p.Config)
	}
	if p.Dir == "" {
		return nil, errors.New("test: the directory of the result is required")
	}
	logger := p.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &freezer{cfg: cfg, dir: p.Dir, label: p.Label, logger: logger}, nil
}

// freezer is the provider of a configuration. The mutex is held for a whole call, so a
// concurrent Thaw waits for the first one and returns its result.
type freezer struct {
	cfg    Config
	dir    string
	label  string
	logger *slog.Logger

	mu sync.Mutex
	// frozen is set by a successful Freeze.
	frozen bool
	// thawed is set by the first Thaw after a successful Freeze, which releases the
	// source whatever its context is; thawErr is its result.
	thawed  bool
	thawErr error
}

// Name implements hook.Freezer.
func (f *freezer) Name() string {
	return Provider
}

// Freeze removes the result file, pauses and fails with FailFreeze.
func (f *freezer) Freeze(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frozen, f.thawed, f.thawErr = false, false, nil
	if f.cfg.File != "" {
		err := os.Remove(filepath.Join(f.dir, f.cfg.File))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return f.finish("freeze failed", err)
		}
	}
	if err := pause(ctx, time.Duration(f.cfg.PauseFreeze)); err != nil {
		return f.finish("freeze canceled", err)
	}
	if f.cfg.FailFreeze != "" {
		return f.finish("freeze failed", errors.New(f.cfg.FailFreeze))
	}
	if err := f.finish("freeze ok", nil); err != nil {
		return err
	}
	f.frozen = true
	return nil
}

// Thaw pauses, fails with FailThaw or writes the label to the result file.
func (f *freezer) Thaw(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.thawed:
		// The error of the journal does not change the result of the first Thaw.
		_ = f.finish("thaw repeat", nil)
		return f.thawErr
	case !f.frozen:
		_ = f.finish("thaw idle", nil)
		return nil
	}
	f.thawed = true
	call, err := f.thaw(ctx)
	f.thawErr = f.finish(call, err)
	return f.thawErr
}

// thaw does the work of the first Thaw after a successful Freeze and returns the line
// of the journal with the error. The source is released before the pause, so the end
// of ctx cuts only the pause and the writing of the result file, even without a pause.
func (f *freezer) thaw(ctx context.Context) (string, error) {
	if err := pause(ctx, time.Duration(f.cfg.PauseThaw)); err != nil {
		return "thaw canceled", err
	}
	if err := ctx.Err(); err != nil {
		return "thaw canceled", err
	}
	if f.cfg.FailThaw != "" {
		return "thaw failed", errors.New(f.cfg.FailThaw)
	}
	if f.cfg.File != "" {
		err := writeAtomic(ctx, filepath.Join(f.dir, f.cfg.File), []byte(f.label))
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
			return "thaw canceled", err
		}
		if err != nil {
			return "thaw failed", err
		}
	}
	return "thaw ok", nil
}

// finish logs the line of a call and appends it to the journal, which it creates with
// the directory of the result; it returns err joined with the error of the journal.
func (f *freezer) finish(line string, err error) error {
	journalErr := os.MkdirAll(f.dir, 0o700)
	var file *os.File
	if journalErr == nil {
		file, journalErr = os.OpenFile(filepath.Join(f.dir, JournalName),
			os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	}
	if journalErr == nil {
		_, journalErr = file.WriteString(line + "\n")
		journalErr = errors.Join(journalErr, file.Close())
	}
	if journalErr != nil && line == "freeze ok" {
		line = "freeze failed"
	}
	f.logger.Info("test freezer call", "call", line)
	return errors.Join(err, journalErr)
}

// pause waits for d or for the end of ctx, whichever comes first; a zero d does not
// wait.
func pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// writeAtomic writes content to path through a temporary file with a unique name in
// the same directory, which it creates, and a rename; the end of ctx before the rename
// removes the temporary file and returns the error of ctx.
func writeAtomic(ctx context.Context, path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	temp := file.Name()
	_, err = file.Write(content)
	err = errors.Join(err, file.Close())
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = os.Rename(temp, path)
	}
	if err != nil {
		_ = os.Remove(temp)
	}
	return err
}
