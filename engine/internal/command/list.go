// cspell:ignore duplicacy

// Package command is documented in command.go.
package command

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/megalomania428/mega-doub/engine/pkg/dup"
	"github.com/megalomania428/mega-doub/internal/cli"
	"github.com/megalomania428/mega-doub/pkg/model"
)

// msgNoRevisions is the msg of the record of list for a storage without revisions of
// storage.snapshot_id.
const msgNoRevisions = "no revisions"

// operationList is the operation of list in the records storage operation failed and
// revision not found.
const operationList = "list"

// noData stands in the output of list for an empty tag and for a count that the
// metadata of the revision lack.
const noData = "-"

// list runs the command list with the storage without the run lock and without
// global.copy_dir and writes its table to out: without --revision a line per revision of
// storage.snapshot_id, with --revision N the line of the revision N, with --files too
// the entries of the revision N. A storage without a config is the record of
// notInitialized and no revisions is the record no revisions, both with the exit code 3;
// a revision that the storage lacks is the record revision not found with the exit code
// 2. Nothing goes to out on these failures; a failed write of the table may leave a part
// of it in out.
func (sr storageRun) list(ctx context.Context, opts cli.List, out io.Writer) int {
	sr.operation = operationOpen
	sr.read = true
	sr.options = []dup.SessionOption{dup.WithThreads(sr.loaded.Config.Storage.Threads)}
	return sr.run(ctx, func(ctx context.Context, session *dup.Session) int {
		if opts.Files {
			return sr.listFiles(ctx, session, opts.Revision, out)
		}
		return sr.listRevisions(ctx, session, opts.Revision, out)
	})
}

// listRevisions writes to out the table of all the revisions for the number 0, of the
// revision of the number otherwise: the number, the start time in RFC 3339 in the local
// zone, the tag, the count of the files and their bytes from the metadata.
func (sr storageRun) listRevisions(ctx context.Context, session *dup.Session, number int,
	out io.Writer) int {
	revisions, err := session.Revisions(ctx)
	if err != nil {
		return sr.failed(ctx, stepFailure{operation: operationList, err: err,
			session: session})
	}
	if number > 0 {
		i := slices.IndexFunc(revisions, func(r dup.Revision) bool {
			return r.Number == number
		})
		if i < 0 {
			return sr.failed(ctx, stepFailure{operation: operationList,
				err: fmt.Errorf("%w: %d", dup.ErrRevisionNotFound, number), session: session})
		}
		revisions = revisions[i : i+1]
	}
	if len(revisions) == 0 {
		sr.logger.Error(msgNoRevisions, sr.storageAttrs()...)
		return model.ExitStorage
	}
	rows := make([][]string, 0, len(revisions))
	for _, r := range revisions {
		if ctx.Err() != nil {
			return model.ExitInterrupted
		}
		rows = append(rows, []string{strconv.Itoa(r.Number),
			r.Time.Local().Format(time.RFC3339), cmp.Or(r.Tag, noData), count(r.Files),
			count(r.Bytes)})
	}
	header := []string{"REVISION", "TIME", "TAG", "FILES", "BYTES"}
	return writeTable(ctx, sr.logger, out, header, rows)
}

// listFiles writes to out the table of the entries of the revision in the order of the
// snapshot: the mode with the type of the entry, the size in bytes, the time of the
// modification in RFC 3339 in the local zone and the path relative to global.copy_dir,
// with / at the end of a directory, as the patterns of restore expect it.
func (sr storageRun) listFiles(ctx context.Context, session *dup.Session, revision int,
	out io.Writer) int {
	files, err := session.Files(ctx, revision)
	if err != nil {
		return sr.failed(ctx, stepFailure{operation: operationList, err: err,
			session: session})
	}
	rows := make([][]string, 0, len(files))
	for _, f := range files {
		if ctx.Err() != nil {
			return model.ExitInterrupted
		}
		rows = append(rows, []string{f.Mode.String(), strconv.FormatInt(f.Size, 10),
			f.Time.Local().Format(time.RFC3339), f.Path})
	}
	return writeTable(ctx, sr.logger, out, []string{"MODE", "SIZE", "TIME", "PATH"}, rows)
}

// count returns the text of a count of the metadata of a revision, noData for 0:
// duplicacy keeps the count of the files and their bytes only when both are above 0.
func count(n int64) string {
	if n == 0 {
		return noData
	}
	return strconv.FormatInt(n, 10)
}

// listWriter checks for cancellation during Flush, when tabwriter sends the rows to
// the output. It cannot interrupt a write already in progress.
type listWriter struct {
	ctx context.Context
	out io.Writer
}

// Write stops the next write after cancellation, including during a buffered flush.
func (w listWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.out.Write(p)
}

// writeTable quotes cells that would split a row or start a tabwriter escape. It
// buffers the small writes of the padded columns before sending them to out.
func writeTable(ctx context.Context, logger *slog.Logger, out io.Writer,
	header []string, rows [][]string) int {
	buf := bufio.NewWriter(listWriter{ctx: ctx, out: out})
	w := tabwriter.NewWriter(buf, 0, 0, 2, ' ', 0)
	for _, cells := range append([][]string{header}, rows...) {
		if ctx.Err() != nil {
			return model.ExitInterrupted
		}
		line := make([]string, len(cells))
		for i, c := range cells {
			line[i] = c
			if strings.ContainsFunc(c, unicode.IsControl) || !utf8.ValidString(c) {
				line[i] = strconv.Quote(c)
			}
		}
		if _, err := fmt.Fprintln(w, strings.Join(line, "\t")); err != nil {
			if ctx.Err() != nil {
				return model.ExitInterrupted
			}
			return outputFailed(logger, err)
		}
	}
	err := w.Flush()
	if err == nil {
		err = buf.Flush()
	}
	if ctx.Err() != nil {
		return model.ExitInterrupted
	}
	if err != nil {
		return outputFailed(logger, err)
	}
	return model.ExitOK
}
