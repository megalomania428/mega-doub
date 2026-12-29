// cspell:ignore dbsource gtid gtids mariadb mysqlconn mysqldump

// Package mysqldump is documented in mysqldump.go.
package mysqldump

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/dbsource"
)

// systemSchemas are the schemas that the source never dumps.
var systemSchemas = []string{"information_schema", "performance_schema", "mysql", "sys"}

// baseArgs come before args, so an option of args that turns one of them off wins.
// Without the date a complete dump ends with marker, unless an option of args changes
// its format.
var baseArgs = []string{"--single-transaction", "--routines", "--events", "--triggers",
	"--skip-dump-date"}

// gtidArg follows baseArgs for mysqldump: without it a dump from a server with GTIDs
// sets GTID_PURGED, which breaks the restore into a server with the same transactions.
const gtidArg = "--set-gtid-purged=OFF"

// marker is the last line of a complete dump with --skip-dump-date. The leading line
// feed makes it match only a whole line in the kept tail of 4 KiB.
var marker = []byte("\n-- Dump completed\n")

// sqlForm is the form of the artifact of a database.
var sqlForm = dump.Form{Suffix: ".sql"}

// Run dumps every selected database into dst/<name>.sql. The name comes after --, so a
// name that starts with a dash stays a name.
//
// A database that fails before the publication keeps its previous artifact; one that
// fails in Commit after the rename (dump.ErrPublished) has the new one and still fails.
// A failed database does not stop the others.
func (s *Source) Run(ctx context.Context, rt *source.Runtime, dst string) (
	report *source.Report, err error) {
	start := time.Now()
	filter, err := dump.NewFilter(dump.Patterns{Key: keyInclude, Values: s.include},
		dump.Patterns{Key: keyExclude, Values: s.exclude}, systemSchemas...)
	if err != nil {
		return nil, err
	}
	var steps []dbsource.Step[*mysqlconn.Place]
	if *s.conn.Effective().RunOn == mysqlconn.RunOnLocal {
		steps = append(steps, func(ctx context.Context, place *mysqlconn.Place) error {
			return place.CheckClientVersion(ctx, s.program)
		})
	}
	errNoTransport := errors.New(s.program + ": the runtime has no transport")
	place, log, err := dbsource.Open(ctx, rt, errNoTransport, s.open, steps...)
	if err != nil {
		return nil, err
	}
	defer dbsource.Close(place, &report, &err)
	databases, err := place.Client().Databases(ctx)
	if err != nil {
		return nil, err
	}
	checkRoutines, own := s.routineCheck(ctx, place)
	dst = filepath.Clean(dst)
	// _globals goes before the databases, and its failure does not stop them.
	globals := dump.Globals{On: s.globals,
		Dump: func(ctx context.Context, file string) (source.Artifact, error) {
			return s.dumpGlobals(ctx, place, file)
		}}.Run(ctx, log, dst)
	work := func(ctx context.Context, database string) ([]source.Artifact, error) {
		if err := checkRoutines(database); err != nil {
			return nil, err
		}
		art, err := s.dumpDatabase(ctx, place, log, dst, database, own)
		if err != nil {
			return nil, err
		}
		return []source.Artifact{art}, nil
	}
	report, err = dump.RunItems(ctx, dst, databases, work, dump.WithFilter(filter),
		dump.WithForms(sqlForm), dump.WithParallel(s.parallel), dump.WithLogger(log))
	report, err = globals.Add(report, err)
	report.Duration = time.Since(start)
	return report, err
}

// open opens the place of the connection fields for the family of the program with the
// transports and the secrets of rt and with log.
func (s *Source) open(ctx context.Context, rt *source.Runtime,
	log *slog.Logger) (*mysqlconn.Place, error) {
	return s.conn.Open(ctx, mysqlconn.WithFamily(s.family),
		mysqlconn.WithTransport(rt.Transport), mysqlconn.WithLocalTransport(rt.LocalTransport),
		mysqlconn.WithSecrets(rt.Secrets), mysqlconn.WithLogger(log))
}

// argv returns the arguments of the program for the database after those of the
// connection fields: baseArgs, gtidArg for mysqldump, own, args, then -- and the
// database.
func (s *Source) argv(database string, own ...string) []string {
	argv := slices.Clone(baseArgs)
	if s.family == mysqlconn.FamilyMySQL {
		argv = append(argv, gtidArg)
	}
	return slices.Concat(argv, own, s.args, []string{"--", database})
}

// dumpDatabase runs the program for the database into dst/<name>.sql. With a password
// or an option file in the connection fields the programs of MySQL skip the login
// paths, which could replace them.
//
// A failed write stops the program and comes before its error; the next Create removes
// a part that Abort could not remove.
func (s *Source) dumpDatabase(ctx context.Context, place *mysqlconn.Place,
	log *slog.Logger, dst, database string, own []string) (source.Artifact, error) {
	path, err := dump.Path(dst, database, sqlForm)
	if err != nil {
		return source.Artifact{}, err
	}
	opts := []mysqlconn.Option{mysqlconn.WithArgs(s.argv(database, own...)...)}
	if s.family == mysqlconn.FamilyMySQL {
		opts = append(opts, mysqlconn.WithoutLoginPaths())
	}
	cmd, err := place.Command(ctx, s.program, opts...)
	if err != nil {
		return source.Artifact{}, err
	}
	w, err := dump.Create(path, dump.WithKind(source.KindSQL), dump.WithTail(marker))
	if err != nil {
		return source.Artifact{}, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := dump.NewSink(cancel, "", w)
	stderr := lines.NewWriter(mysqlconn.Output(log, slog.LevelInfo, s.program, "stderr",
		"item", database))
	cmd.Stdout, cmd.Stderr = out, stderr
	runErr := place.Transport().Run(runCtx, cmd)
	stderr.Flush()
	if err := firstErr(out.Err(), runErr); err != nil {
		_ = w.Abort()
		return source.Artifact{}, err
	}
	return w.Commit(ctx)
}

// firstErr returns the first error that is not nil: the failed write before the error
// of the program.
func firstErr(writeErr, runErr error) error {
	if writeErr != nil {
		return writeErr
	}
	return runErr
}
