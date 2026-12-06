// cspell:ignore testfreezer

package testfreezer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/hook"
)

func TestRegister(t *testing.T) {
	Register()
	Register()
	if _, ok := config.FreezerDecoderFor(Provider); !ok {
		t.Fatalf("config.FreezerDecoderFor(%q) ok = false", Provider)
	}
	cfg := Config{FreezerBase: config.FreezerBase{Provider: Provider}}
	got, err := hook.BuildFreezer(Provider, hook.WithFreezerConfig(cfg),
		hook.WithFreezerDir(t.TempDir()))
	if err != nil {
		t.Fatalf("hook.BuildFreezer() error = %v", err)
	}
	if got.Name() != Provider {
		t.Errorf("hook.BuildFreezer().Name() = %q, want %q", got.Name(), Provider)
	}
}

func Test_decode(t *testing.T) {
	type args struct {
		text string
	}
	tests := []struct {
		name    string
		args    args
		want    config.FreezerConfig
		wantErr bool
	}{
		{name: "all fields", args: args{text: "provider: test\nfail_freeze: no lock\n" +
			"fail_thaw: no stop\npause_freeze: 2s\npause_thaw: 1m\nfile: backup_label\n" +
			"token: env:TOKEN\n"},
			want: Config{FreezerBase: config.FreezerBase{Provider: Provider},
				FailFreeze: "no lock", FailThaw: "no stop",
				PauseFreeze: config.Duration(2 * time.Second),
				PauseThaw:   config.Duration(time.Minute), File: "backup_label",
				Token: "env:TOKEN"}},
		{name: "unknown key", args: args{text: "provider: test\nlabel: x\n"},
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Load([]byte(tt.args.text), &doc); err != nil {
				t.Fatal(err)
			}
			got, err := decode(doc.Content[0], yaml.WithKnownFields())
			if (err != nil) != tt.wantErr {
				t.Fatalf("decode() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("decode() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Validate(t *testing.T) {
	type fields struct {
		cfg Config
	}
	tests := []struct {
		name   string
		fields fields
		want   []config.Problem
	}{
		{name: "empty"},
		{name: "name", fields: fields{cfg: Config{File: "backup_label"}}},
		{name: "nested file", fields: fields{cfg: Config{File: "data/backup_label"}},
			want: []config.Problem{{Path: "file",
				Message: "file must be a name in the directory of the result"}}},
		{name: "absolute file", fields: fields{cfg: Config{File: "/backup_label"}},
			want: []config.Problem{{Path: "file",
				Message: "file must be a name in the directory of the result"}}},
		{name: "file outside", fields: fields{cfg: Config{File: "../backup_label"}},
			want: []config.Problem{{Path: "file",
				Message: "file must be a name in the directory of the result"}}},
		{name: "root", fields: fields{cfg: Config{File: "/"}},
			want: []config.Problem{{Path: "file",
				Message: "file must be a name in the directory of the result"}}},
		{name: "directory itself", fields: fields{cfg: Config{File: "."}},
			want: []config.Problem{{Path: "file",
				Message: "file must be a name in the directory of the result"}}},
		{name: "journal file", fields: fields{cfg: Config{File: JournalName}},
			want: []config.Problem{{Path: "file",
				Message: "file must not be the journal " + JournalName}}},
		{name: "journal file in other case", fields: fields{cfg: Config{
			File: "TestFreezer.journal"}},
			want: []config.Problem{{Path: "file",
				Message: "file must not be the journal " + JournalName}}},
		{name: "negative pauses", fields: fields{cfg: Config{
			PauseFreeze: config.Duration(-time.Second),
			PauseThaw:   config.Duration(-time.Second)}},
			want: []config.Problem{
				{Path: "pause_freeze", Message: "pause_freeze must not be negative"},
				{Path: "pause_thaw", Message: "pause_thaw must not be negative"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.fields.cfg.Validate(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Validate() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_build(t *testing.T) {
	type args struct {
		opts []hook.FreezerOption
	}
	cfg := Config{FreezerBase: config.FreezerBase{Provider: Provider}}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{name: "no logger", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(cfg), hook.WithFreezerDir("/var/copy/db/pg")}}},
		{name: "no configuration", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerDir("/var/copy/db/pg")}},
			wantErr: "test: unexpected configuration type <nil>"},
		{name: "no directory", args: args{opts: []hook.FreezerOption{
			hook.WithFreezerConfig(cfg)}},
			wantErr: "test: the directory of the result is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := build(tt.args.opts...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("build() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("build() error = %v", err)
			}
			if got.Name() != Provider {
				t.Errorf("build().Name() = %q, want %q", got.Name(), Provider)
			}
		})
	}
}

// callTimeout bounds one call in the tests, so a call that ignores the cancellation
// fails the test instead of hanging it.
const callTimeout = 30 * time.Second

// cancelDelay is the time from the first access to Done to the cancellation.
const cancelDelay = 50 * time.Millisecond

// cancelOnDone cancels its parent context asynchronously cancelDelay after the first
// access to Done, so the cancellation comes while the call waits: a single check of
// Err or of Done before the wait does not see it.
type cancelOnDone struct {
	context.Context
	cancel context.CancelFunc
	once   sync.Once
}

// Done schedules the cancellation of the parent at the first access and returns the
// channel of the parent, which is not closed by the access itself.
func (c *cancelOnDone) Done() <-chan struct{} {
	c.once.Do(func() {
		time.AfterFunc(cancelDelay, c.cancel)
	})
	return c.Context.Done()
}

// lateCancel is a context that is not canceled until dir has a file with the whole
// content, that is until the writing into dir is complete and before the rename; after
// that, even if the file is gone, Err and Done report the cancellation.
type lateCancel struct {
	context.Context
	dir     string
	content []byte
	seen    atomic.Bool
}

func (c *lateCancel) canceled() bool {
	if c.seen.Load() {
		return true
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(c.dir, entry.Name()))
		if err == nil && bytes.Equal(data, c.content) {
			c.seen.Store(true)
			return true
		}
	}
	return false
}

// Err returns context.Canceled once the content is written.
func (c *lateCancel) Err() error {
	if c.canceled() {
		return context.Canceled
	}
	return nil
}

// Done returns a closed channel once the content is written, otherwise nil.
func (c *lateCancel) Done() <-chan struct{} {
	if !c.canceled() {
		return nil
	}
	done := make(chan struct{})
	close(done)
	return done
}

// loggedCalls returns the values of the field call of the records of the test freezer.
func loggedCalls(t *testing.T, records *bytes.Buffer) []string {
	t.Helper()
	var calls []string
	decoder := json.NewDecoder(records)
	for decoder.More() {
		var record struct {
			Msg  string `json:"msg"`
			Call string `json:"call"`
		}
		if err := decoder.Decode(&record); err != nil {
			t.Fatalf("decoding records: %v", err)
		}
		if record.Msg == "test freezer call" {
			calls = append(calls, record.Call)
		}
	}
	return calls
}

func Test_freezer(t *testing.T) {
	// step is one call and what holds after it.
	type step struct {
		// freeze makes a Freeze, otherwise the step is a Thaw.
		freeze bool
		// wantErr is the text of the error, empty for none.
		wantErr string
		// wantCanceled requires an error that satisfies errors.Is with context.Canceled.
		wantCanceled bool
		// wantFile is the content of the result file after the call, empty for none.
		wantFile string
		// replace is written to the result file after the checks of the step.
		replace string
		// cancelOnDone cancels the context shortly after the first access to its Done in
		// the call, that is while the call waits.
		cancelOnDone bool
	}
	type fields struct {
		cfg Config
		// old is the content of the result file before the calls, empty for none.
		old string
	}
	type args struct {
		steps []step
		// canceled makes the calls with a canceled context.
		canceled bool
		// missing removes the directory of the result before the calls.
		missing bool
	}
	const label = "mega-doub-main-run"
	freeze := step{freeze: true}
	thaw := step{wantFile: label}
	tests := []struct {
		name        string
		fields      fields
		args        args
		wantJournal []string
	}{
		{name: "freeze and thaw",
			fields:      fields{cfg: Config{File: "backup_label"}, old: "old label"},
			args:        args{steps: []step{freeze, thaw}},
			wantJournal: []string{"freeze ok", "thaw ok"}},
		{name: "repeated thaw", fields: fields{cfg: Config{File: "backup_label"},
			old: "old label"},
			args: args{steps: []step{freeze, {wantFile: label, replace: "changed"},
				{wantFile: "changed"}}},
			wantJournal: []string{"freeze ok", "thaw ok", "thaw repeat"}},
		{name: "failed freeze", fields: fields{cfg: Config{File: "backup_label",
			FailFreeze: "no lock"}, old: "old label"},
			args:        args{steps: []step{{freeze: true, wantErr: "no lock"}, {}}},
			wantJournal: []string{"freeze failed", "thaw idle"}},
		{name: "failed thaw", fields: fields{cfg: Config{File: "backup_label",
			FailThaw: "no stop"}},
			args: args{steps: []step{freeze, {wantErr: "no stop"},
				{wantErr: "no stop"}}},
			wantJournal: []string{"freeze ok", "thaw failed", "thaw repeat"}},
		{name: "thaw without freeze", fields: fields{cfg: Config{File: "backup_label"},
			old: "old label"},
			args:        args{steps: []step{{wantFile: "old label"}}},
			wantJournal: []string{"thaw idle"}},
		{name: "canceled freeze", fields: fields{cfg: Config{File: "backup_label",
			PauseFreeze: config.Duration(time.Hour)}, old: "old label"},
			args: args{steps: []step{{freeze: true, wantCanceled: true}, {}},
				canceled: true},
			wantJournal: []string{"freeze canceled", "thaw idle"}},
		{name: "canceled thaw", fields: fields{cfg: Config{File: "backup_label",
			PauseThaw: config.Duration(time.Hour)}, old: "old label"},
			args: args{steps: []step{freeze, {wantCanceled: true},
				{wantCanceled: true}}, canceled: true},
			wantJournal: []string{"freeze ok", "thaw canceled", "thaw repeat"}},
		{name: "canceled thaw without pause", fields: fields{cfg: Config{
			File: "backup_label"}, old: "old label"},
			args: args{steps: []step{freeze, {wantCanceled: true},
				{wantCanceled: true}}, canceled: true},
			wantJournal: []string{"freeze ok", "thaw canceled", "thaw repeat"}},
		{name: "cancel during the pause of freeze", fields: fields{cfg: Config{
			File: "backup_label", PauseFreeze: config.Duration(time.Hour)},
			old: "old label"},
			args: args{steps: []step{{freeze: true, wantCanceled: true,
				cancelOnDone: true}, {}}},
			wantJournal: []string{"freeze canceled", "thaw idle"}},
		{name: "cancel during the pause of thaw", fields: fields{cfg: Config{
			File: "backup_label", PauseThaw: config.Duration(time.Hour)},
			old: "old label"},
			args: args{steps: []step{freeze, {wantCanceled: true, cancelOnDone: true},
				{wantCanceled: true}}},
			wantJournal: []string{"freeze ok", "thaw canceled", "thaw repeat"}},
		{name: "missing directory", fields: fields{cfg: Config{File: "backup_label"}},
			args:        args{steps: []step{freeze, thaw}, missing: true},
			wantJournal: []string{"freeze ok", "thaw ok"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "pg")
			if !tt.args.missing {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, tt.fields.cfg.File)
			if tt.fields.old != "" {
				if err := os.WriteFile(path, []byte(tt.fields.old), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var records bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&records, nil))
			f, err := build(hook.WithFreezerConfig(tt.fields.cfg), hook.WithFreezerDir(dir),
				hook.WithFreezerLogger(logger), hook.WithFreezerLabel(label))
			if err != nil {
				t.Fatalf("build() error = %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.args.canceled {
				cancel()
			}
			var wantFile string
			for i, st := range tt.args.steps {
				callCtx := ctx
				if st.cancelOnDone {
					callCtx = &cancelOnDone{Context: ctx, cancel: cancel}
				}
				done := make(chan error, 1)
				go func() {
					if st.freeze {
						done <- f.Freeze(callCtx)
					} else {
						done <- f.Thaw(callCtx)
					}
				}()
				var err error
				select {
				case err = <-done:
				case <-time.After(callTimeout):
					t.Fatalf("step %d did not return after %v", i, callTimeout)
				}
				got := ""
				if err != nil {
					got = err.Error()
				}
				switch {
				case st.wantCanceled:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("step %d error = %v, want context.Canceled", i, err)
					}
				case got != st.wantErr:
					t.Errorf("step %d error = %q, want %q", i, got, st.wantErr)
				}
				data, err := os.ReadFile(path)
				switch {
				case st.wantFile == "" && !errors.Is(err, os.ErrNotExist):
					t.Errorf("step %d result file: error = %v, content %q, want no file",
						i, err, data)
				case st.wantFile != "" && string(data) != st.wantFile:
					t.Errorf("step %d result file = %q, error = %v, want %q", i, data, err,
						st.wantFile)
				}
				wantFile = st.wantFile
				if st.replace != "" {
					if err := os.WriteFile(path, []byte(st.replace), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			journal, err := ReadJournal(dir)
			if err != nil {
				t.Fatalf("ReadJournal() error = %v", err)
			}
			if !reflect.DeepEqual(journal, tt.wantJournal) {
				t.Errorf("ReadJournal() = %q, want %q", journal, tt.wantJournal)
			}
			if calls := loggedCalls(t, &records); !reflect.DeepEqual(calls, tt.wantJournal) {
				t.Errorf("logged calls = %q, want %q", calls, tt.wantJournal)
			}
			wantNames := []string{JournalName}
			if wantFile != "" {
				wantNames = append(wantNames, tt.fields.cfg.File)
			}
			sort.Strings(wantNames)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			if !reflect.DeepEqual(names, wantNames) {
				t.Errorf("directory of the result = %q, want %q", names, wantNames)
			}
		})
	}
}

func Test_writeAtomic(t *testing.T) {
	type args struct {
		content string
		// canceled makes the context report the cancellation once the temporary file
		// has the whole content.
		canceled bool
	}
	tests := []struct {
		name         string
		args         args
		wantCanceled bool
	}{
		{name: "written", args: args{content: "label"}},
		{name: "canceled", args: args{content: "label", canceled: true},
			wantCanceled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "pg")
			path := filepath.Join(dir, "backup_label")
			ctx := context.Background()
			if tt.args.canceled {
				ctx = &lateCancel{Context: ctx, dir: dir, content: []byte(tt.args.content)}
			}
			err := writeAtomic(ctx, path, []byte(tt.args.content))
			if tt.wantCanceled {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("writeAtomic() error = %v, want context.Canceled", err)
				}
			} else if err != nil {
				t.Fatalf("writeAtomic() error = %v", err)
			}
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			var wantNames []string
			if !tt.wantCanceled {
				wantNames = []string{"backup_label"}
				data, err := os.ReadFile(path)
				if err != nil || string(data) != tt.args.content {
					t.Errorf("result file = %q, error = %v, want %q", data, err,
						tt.args.content)
				}
			}
			if !reflect.DeepEqual(names, wantNames) {
				t.Errorf("directory of the result = %q, want %q", names, wantNames)
			}
		})
	}
}

func Test_freezer_Freeze_journal(t *testing.T) {
	type args struct {
		// full makes the journal a link to /dev/full, which opens and fails to write;
		// otherwise the journal is a directory, which fails to open.
		full bool
	}
	tests := []struct {
		name string
		args args
	}{
		{name: "open fails"},
		{name: "write fails", args: args{full: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			journal := filepath.Join(dir, JournalName)
			if tt.args.full {
				if _, err := os.Stat("/dev/full"); err != nil {
					t.Skipf("no /dev/full: %v", err)
				}
				if err := os.Symlink("/dev/full", journal); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(journal, 0o700); err != nil {
				t.Fatal(err)
			}
			var records bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&records, nil))
			f, err := build(hook.WithFreezerConfig(Config{File: "backup_label"}),
				hook.WithFreezerDir(dir), hook.WithFreezerLogger(logger),
				hook.WithFreezerLabel("mega-doub-main-run"))
			if err != nil {
				t.Fatalf("build() error = %v", err)
			}
			ctx := context.Background()
			if err := f.Freeze(ctx); err == nil {
				t.Error("Freeze() error = nil, want the error of the journal")
			}
			if err := f.Thaw(ctx); err != nil {
				t.Errorf("Thaw() error = %v, want nil", err)
			}
			want := []string{"freeze failed", "thaw idle"}
			if calls := loggedCalls(t, &records); !reflect.DeepEqual(calls, want) {
				t.Errorf("logged calls = %q, want %q", calls, want)
			}
			_, err = os.Stat(filepath.Join(dir, "backup_label"))
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("result file: error = %v, want no file", err)
			}
		})
	}
}

func Test_freezer_Thaw_journal(t *testing.T) {
	type fields struct {
		cfg Config
	}
	type args struct {
		// thaws is the number of the calls of Thaw before the journal breaks.
		thaws int
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		wantErr string
	}{
		{name: "idle", fields: fields{cfg: Config{FailFreeze: "no lock"}}},
		{name: "repeat", fields: fields{cfg: Config{FailThaw: "no stop"}},
			args: args{thaws: 1}, wantErr: "no stop"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			f, err := build(hook.WithFreezerConfig(tt.fields.cfg), hook.WithFreezerDir(dir))
			if err != nil {
				t.Fatalf("build() error = %v", err)
			}
			ctx := context.Background()
			_ = f.Freeze(ctx)
			for range tt.args.thaws {
				_ = f.Thaw(ctx)
			}
			journal := filepath.Join(dir, JournalName)
			if err := os.Remove(journal); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(journal, 0o700); err != nil {
				t.Fatal(err)
			}
			got := ""
			if err := f.Thaw(ctx); err != nil {
				got = err.Error()
			}
			if got != tt.wantErr {
				t.Errorf("Thaw() error = %q, want %q", got, tt.wantErr)
			}
		})
	}
}

func TestReadJournal(t *testing.T) {
	dir := t.TempDir()
	got, err := ReadJournal(dir)
	if err != nil || got != nil {
		t.Errorf("ReadJournal() = %q, %v, want no lines", got, err)
	}
}
