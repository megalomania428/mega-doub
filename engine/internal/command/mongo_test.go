// cspell:ignore fsynclock testfreezer

package command

import (
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/engine/pkg/freezer/mongofsync"
	"github.com/megalomania428/mega-doub/engine/pkg/source/mongodb"
	"github.com/megalomania428/mega-doub/internal/testfreezer"
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/model"
)

// mongoFreezeFiles is the source files of the directory /srv/data with the freezer
// provider mongo-fsynclock as a flow mapping.
const mongoFreezeFiles = "{type: files, id: data, paths: ['/srv/./data'], " +
	"hooks: {freeze: {provider: mongo-fsynclock}}}"

// mongoSetupRecord is the record of fakeMongoSetup with the logger of the command
// without its time field: a logger with other attributes or a group writes another one.
const mongoSetupRecord = `level=INFO msg="fake mongo setup" probe=1`

// fakeMongoSetup is the setup of mongo-tools of the tests: every call writes the record
// fake mongo setup with the attribute probe with the logger that it gets.
func fakeMongoSetup(logger *slog.Logger) {
	logger.Info("fake mongo setup", "probe", 1)
}

// countMongoSetup returns the setup of mongo-tools of the tests that counts its calls
// in calls. A call with another logger than that of the command writes no record of
// the command or another record than mongoSetupRecord, so the tests compare the calls
// with the records mongoSetupRecord.
func countMongoSetup(calls *int) func(*slog.Logger) {
	return func(logger *slog.Logger) {
		*calls++
		fakeMongoSetup(logger)
	}
}

func Test_handle_validateMongo(t *testing.T) {
	type args struct {
		// source is the source of the target local as a flow mapping.
		source string
	}
	tests := []struct {
		name string
		args args
		want int
		// problem is the pattern of the path of the only problem, the configuration is
		// valid when it is empty; message is the text of the problem.
		problem, message string
	}{
		{
			name: "mongodb",
			args: args{source: "{type: mongodb, id: databases}"},
			want: model.ExitOK,
		},
		{
			name: "files with freeze mongo-fsynclock",
			args: args{source: mongoFreezeFiles},
			want: model.ExitOK,
		},
		{
			name: "mongo-fsynclock with replica_set",
			args: args{source: "{type: files, id: data, paths: ['/srv/./data'], " +
				"hooks: {freeze: {provider: mongo-fsynclock, replica_set: rs0}}}"},
			want:    model.ExitConfig,
			problem: `targets\[0\]\.sources\[0\]\.hooks\.freeze\.replica_set`,
			message: "is not allowed: mongo-fsynclock locks one server",
		},
		{
			name: "mongodb with uri and user",
			args: args{source: "{type: mongodb, id: databases, " +
				"uri: 'plain:mongodb://localhost:27017', user: backup}"},
			want:    model.ExitConfig,
			problem: `targets\[0\]\.sources\[0\]\.user`,
			message: "is not allowed with uri",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			path := s.writeTargets(t, targetLocal("["+tt.args.source+"]"))
			got, stdout, stderr := execute(t, Deps{}, "config", "validate", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if stdout != "" {
				t.Errorf("cli.Execute() stdout = %q, want none", stdout)
			}
			record := `level=INFO msg="configuration is valid" config=` +
				slogValue(t, path)
			if tt.problem != "" {
				record = `level=ERROR msg="invalid configuration" file=` +
					slogValue(t, path) + ` line=\d+ column=\d+ path=` + tt.problem +
					` error="` + tt.message + `"`
			}
			matchRecords(t, textRecords(stderr), []string{record})
		})
	}
}

// mongoTestSource is a source configuration of the tests of hasMongo.
type mongoTestSource struct {
	config.SourceBase
}

// Validate finds no problems.
func (mongoTestSource) Validate() []config.Problem {
	return nil
}

// mongoTestFreezer is a configuration of a freezer provider of the tests of hasMongo.
type mongoTestFreezer struct {
	config.FreezerBase
}

// Validate finds no problems.
func (mongoTestFreezer) Validate() []config.Problem {
	return nil
}

// mongoTestFiles is the source files data with hooks, nil for none.
func mongoTestFiles(hooks *config.Hooks) mongoTestSource {
	return mongoTestSource{config.SourceBase{Type: "files", ID: "data", Hooks: hooks}}
}

// mongoTestFreeze is the hooks of a source with the freezer provider.
func mongoTestFreeze(provider string) *config.Hooks {
	return &config.Hooks{Freeze: &config.Freeze{
		Config: mongoTestFreezer{config.FreezerBase{Provider: provider}}}}
}

// mongoTestConfig is a configuration with one target for each list of sources.
func mongoTestConfig(targets ...[]config.SourceConfig) *config.Config {
	c := &config.Config{}
	for _, sources := range targets {
		c.Targets = append(c.Targets, config.Target{Sources: sources})
	}
	return c
}

func Test_hasMongo(t *testing.T) {
	mongo := mongoTestSource{config.SourceBase{Type: mongodb.Type, ID: "databases"}}
	type args struct {
		c *config.Config
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{name: "no targets", args: args{c: mongoTestConfig()}},
		{name: "target without sources", args: args{c: mongoTestConfig(nil)}},
		{
			name: "files without hooks",
			args: args{c: mongoTestConfig([]config.SourceConfig{mongoTestFiles(nil)})},
		},
		{
			name: "hooks without freeze",
			args: args{c: mongoTestConfig([]config.SourceConfig{
				mongoTestFiles(&config.Hooks{})})},
		},
		{
			name: "freeze not decoded",
			args: args{c: mongoTestConfig([]config.SourceConfig{
				mongoTestFiles(&config.Hooks{Freeze: &config.Freeze{}})})},
		},
		{
			name: "freeze pg-backup",
			args: args{c: mongoTestConfig([]config.SourceConfig{
				mongoTestFiles(mongoTestFreeze("pg-backup"))})},
		},
		{
			name: "source rclone",
			args: args{c: mongoTestConfig([]config.SourceConfig{
				mongoTestSource{config.SourceBase{Type: "rclone", ID: "remote"}}})},
		},
		{
			name: "source mongodb",
			args: args{c: mongoTestConfig([]config.SourceConfig{mongo})},
			want: true,
		},
		{
			name: "freeze mongo-fsynclock",
			args: args{c: mongoTestConfig([]config.SourceConfig{
				mongoTestFiles(mongoTestFreeze(mongofsync.Provider))})},
			want: true,
		},
		{
			name: "source mongodb in the second target",
			args: args{c: mongoTestConfig([]config.SourceConfig{mongoTestFiles(nil)},
				[]config.SourceConfig{mongoTestFiles(nil), mongo})},
			want: true,
		},
		{
			name: "freeze mongo-fsynclock in the second target",
			args: args{c: mongoTestConfig([]config.SourceConfig{mongoTestFiles(nil)},
				[]config.SourceConfig{mongoTestFiles(nil),
					mongoTestFiles(mongoTestFreeze(mongofsync.Provider))})},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasMongo(tt.args.c); got != tt.want {
				t.Errorf("hasMongo() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Only a backup with MongoDB sets mongo-tools up, once, after the run lock and before
// the session of the storage opens.
//
// Without initialize the backup stops at the session and needs no MongoDB server; with
// it the sources come from deps and the backup fails on the empty copy directory.
func Test_handle_backupConfigureMongo(t *testing.T) {
	type args struct {
		// sources are the sources of the target local as a flow sequence.
		sources string
		// command is the arguments of the command before -c.
		command []string
		// initialize initializes the storage before the command.
		initialize bool
		// deps are the dependencies of the command without ConfigureMongo.
		deps Deps
	}
	tests := []struct {
		name string
		args args
		want int
		// wantCalls is the number of the setups of mongo-tools.
		wantCalls int
	}{
		{
			name: "collection of mongodb",
			args: args{sources: "[{type: mongodb, id: databases}]",
				command: []string{"backup"}, initialize: true,
				deps: Deps{NewSource: emptySource}},
			want:      model.ExitStorage,
			wantCalls: 1,
		},
		{
			name: "collection of files",
			args: args{sources: "[{type: files, id: data, paths: ['/srv/./data']}]",
				command: []string{"backup"}, initialize: true,
				deps: Deps{NewSource: emptySource}},
			want: model.ExitStorage,
		},
		{
			name: "source mongodb",
			args: args{sources: "[{type: mongodb, id: databases}]",
				command: []string{"backup"}},
			want:      model.ExitStorage,
			wantCalls: 1,
		},
		{
			name: "files with freeze mongo-fsynclock",
			args: args{sources: "[" + mongoFreezeFiles + "]",
				command: []string{"backup"}},
			want:      model.ExitStorage,
			wantCalls: 1,
		},
		{
			name: "mongodb and mongo-fsynclock",
			args: args{
				sources: "[{type: mongodb, id: databases}, " + mongoFreezeFiles + "]",
				command: []string{"backup"}},
			want:      model.ExitStorage,
			wantCalls: 1,
		},
		{
			name: "files with freeze pg-backup",
			args: args{sources: "[" + freezeFiles + "]", command: []string{"backup"}},
			want: model.ExitStorage,
		},
		{
			name: "config validate",
			args: args{sources: "[{type: mongodb, id: databases}]",
				command: []string{"config", "validate"}},
			want: model.ExitOK,
		},
		{
			name: "dry run",
			args: args{sources: "[{type: mongodb, id: databases}]",
				command: []string{"backup", "--dry-run"}},
			want: model.ExitOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			if tt.args.initialize {
				s.initialize(t)
			}
			path := s.writeTargets(t, targetLocal(tt.args.sources))
			args := append(slices.Clone(tt.args.command), "-c", path)
			calls := 0
			deps := tt.args.deps
			deps.ConfigureMongo = countMongoSetup(&calls)
			got, _, stderr := execute(t, deps, args...)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if tt.args.initialize && !strings.Contains(stderr, "id=SNAPSHOT_EMPTY") {
				t.Errorf("cli.Execute() stderr = %s, want the record of an empty copy "+
					"directory after the collection", stderr)
			}
			n := len(slices.DeleteFunc(storageRecords(stderr), func(r string) bool {
				return r != mongoSetupRecord
			}))
			if calls != tt.wantCalls || n != tt.wantCalls {
				t.Errorf("calls of ConfigureMongo = %d, records fake mongo setup = %d, "+
					"want %d of both: %s", calls, n, tt.wantCalls, stderr)
			}
		})
	}
}

// A backup sets mongo-tools up once before the recovery of the freezes, where the
// provider mongo-fsynclock opens its server with mongo-tools, also without a source
// mongodb.
func Test_handle_backupConfigureMongoBeforeRecovery(t *testing.T) {
	testfreezer.Register()
	// recovered is the source with the freeze of the provider test left by a run.
	const recovered = "{type: files, id: data, paths: ['/srv/./data'], " +
		"hooks: {freeze: {provider: test, recoverable: true}}}"
	type args struct {
		// mongo is the source with MongoDB before the recovered one as a flow mapping.
		mongo string
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{
			name: "source mongodb",
			args: args{mongo: "{type: mongodb, id: databases}"},
			want: model.ExitStorage,
		},
		{
			name: "files with freeze mongo-fsynclock",
			args: args{mongo: "{type: files, id: locked, paths: ['/srv/./locked'], " +
				"hooks: {freeze: {provider: mongo-fsynclock}}}"},
			want: model.ExitStorage,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInitSetup(t)
			dst := filepath.Join(s.copyDir, "local", "data")
			marker := filepath.Join(s.stateDir, "hooks", "local", "data.freeze")
			for _, dir := range []string{filepath.Dir(marker), dst} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writeFiles(t, map[string]string{
				marker: freezeMarker("data"),
				filepath.Join(dst, testfreezer.StateName): "fake-label",
			})
			sources := "[" + tt.args.mongo + ", " + recovered + "]"
			path := s.writeTargets(t, targetLocal(sources))
			calls := 0
			got, _, stderr := execute(t, Deps{ConfigureMongo: countMongoSetup(&calls)},
				"backup", "-c", path)
			if got != tt.want {
				t.Errorf("cli.Execute() = %v, want %v: %s", got, tt.want, stderr)
			}
			if calls != 1 {
				t.Errorf("calls of ConfigureMongo = %d, want 1: %s", calls, stderr)
			}
			findRecords(t, storageRecords(stderr), []string{
				regexp.QuoteMeta(mongoSetupRecord),
				`level=INFO msg="freezer recovered" target=local source=data ` +
					`provider=test marker_age_ms=\d+`,
			})
		})
	}
}
