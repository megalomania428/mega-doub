// cspell:ignore backuped binlog ftwrl gtid mariadb mbstream percona XBSTCK
// cspell:ignore xtrabackup

// Package artifact is documented in artifact.go.
package artifact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/xbstream"
)

// mysqlMarker ends a dump of mysqldump and mariadb-dump and the _globals.sql of their
// sources, with the end of the line before it.
var mysqlMarker = []byte("\n-- Dump completed\n")

// The signature of a stream: the programs compare it as a whole, its last two digits
// are taken for the version.
const (
	streamName    = "XBSTCK"
	streamVersion = "01"
)

// Names of the service files of a physical copy after their prefix. Both programs write
// them after all the data, so a stream cut before them lacks them. They are not always
// the last files: some versions write a few more after the info.
const (
	checkpointsFile = "checkpoints"
	infoFile        = "info"
)

// servicePrefixes are the prefixes of the service files: the first one is of xtrabackup
// and mariadb-backup 10.11, the second one of mariadb-backup 11.
var servicePrefixes = []string{"xtrabackup_", "mariadb_backup_"}

// checkpointsKeys are the first lines of the checkpoints, which both programs require.
var checkpointsKeys = [3]string{"backup_type", "from_lsn", "to_lsn"}

// binlogFile is the result file of the freezer mysql-ftwrl.
const binlogFile = "binlog_status.yaml"

var (
	errNoService   = errors.New("no checkpoints and info files of one program")
	errCutLine     = errors.New("last line is cut")
	errIncremental = errors.New("incremental copy cannot be restored without its base")
	errBinlog      = errors.New("neither binlog off nor binlog on with file and position")
)

// checkMySQLDump checks the marker at the end of a dump or of the globals: only empty
// lines may follow it.
func checkMySQLDump(ctx context.Context, path string) error {
	return checkMarker(ctx, path, mysqlMarker, func(rest []byte) bool {
		return len(bytes.TrimLeft(rest, "\n")) == 0
	})
}

// checkXbstream checks a stream of xtrabackup.
func checkXbstream(ctx context.Context, path string) error {
	return checkStream(ctx, path, xbstream.Percona)
}

// checkMbstream checks a stream of mariadb-backup.
func checkMbstream(ctx context.Context, path string) error {
	return checkStream(ctx, path, xbstream.MariaDB)
}

// checkStream reads the stream at path to its end and checks that the service files of
// the copy are in it: the format has no mark of the end, and a stream cut between two
// files is valid by itself.
func checkStream(ctx context.Context, path string, format xbstream.Format) error {
	return readFile(ctx, path, func(r *reader) error {
		head := make([]byte, len(streamName)+len(streamVersion))
		n, err := io.ReadFull(r, head)
		switch {
		case errors.Is(err, io.EOF):
			return errEmpty
		case errors.Is(err, io.ErrUnexpectedEOF):
			// The reader of the stream reports the cut.
		case err != nil:
			return err
		case otherVersion(head):
			return fmt.Errorf("%w: stream %q", ErrUnsupported, head)
		}
		closed := map[string]bool{}
		_, err = xbstream.Verify(ctx, io.MultiReader(bytes.NewReader(head[:n]), r),
			xbstream.WithFormat(format),
			xbstream.WithClosed(func(name string) { closed[name] = true }))
		if err != nil {
			return err
		}
		_, err = servicePrefix(closed)
		return err
	})
}

// otherVersion tells whether head is the signature of a stream with two other digits.
func otherVersion(head []byte) bool {
	version, ok := strings.CutPrefix(string(head), streamName)
	if !ok || version == streamVersion {
		return false
	}
	return strings.Trim(version, "0123456789") == ""
}

// servicePrefix returns the prefix of the service files among names, the names of the
// files at the top of a copy.
func servicePrefix(names map[string]bool) (string, error) {
	for _, p := range servicePrefixes {
		if names[p+checkpointsFile] && names[p+infoFile] {
			return p, nil
		}
	}
	return "", errNoService
}

// checkBackup checks the service files of the physical copy in the directory at path.
// The files of the data are not read.
func checkBackup(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	prefix, err := servicePrefix(names)
	if err != nil {
		return err
	}
	if _, err := readText(ctx, filepath.Join(path, prefix+infoFile)); err != nil {
		return fmt.Errorf("%s%s: %w", prefix, infoFile, err)
	}
	data, err := readText(ctx, filepath.Join(path, prefix+checkpointsFile))
	if err == nil {
		err = checkCheckpoints(string(data))
	}
	if err != nil {
		return fmt.Errorf("%s%s: %w", prefix, checkpointsFile, err)
	}
	return nil
}

// checkCheckpoints checks the lines of the checkpoints that the programs require before
// they prepare a copy, and that the copy is a full one.
func checkCheckpoints(text string) error {
	lines := strings.Split(text, "\n")
	var values [len(checkpointsKeys)]string
	for i, key := range checkpointsKeys {
		if i >= len(lines) {
			return fmt.Errorf("no line %q", key)
		}
		fields := strings.FieldsFunc(lines[i], asciiSpace)
		if len(fields) != 3 || fields[0] != key || fields[1] != "=" {
			return fmt.Errorf("line %d is not %q with a value", i+1, key)
		}
		values[i] = fields[2]
	}
	for i, value := range values[1:] {
		if _, err := strconv.ParseUint(value, 10, 64); err != nil {
			return fmt.Errorf("%s: %w", checkpointsKeys[i+1], err)
		}
	}
	switch values[0] {
	case "full-backuped", "log-applied", "full-prepared":
		return nil
	case "incremental":
		return errIncremental
	}
	return fmt.Errorf("%w: backup_type %q", ErrUnsupported, values[0])
}

// asciiSpace tells whether fscanf of the programs takes r for a space: it does not do
// so for the other spaces of Unicode.
func asciiSpace(r rune) bool {
	return strings.ContainsRune(" \t\n\v\f\r", r)
}

// readText returns the content of the small text file at path; an empty file and a file
// without the end of its last line are errors.
func readText(ctx context.Context, path string) ([]byte, error) {
	var data []byte
	err := readFile(ctx, path, func(r *reader) (err error) {
		data, err = io.ReadAll(r)
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case len(data) == 0:
		return nil, errEmpty
	case data[len(data)-1] != '\n':
		return nil, errCutLine
	}
	return data, nil
}

// binlogStatus is the content of binlogFile.
type binlogStatus struct {
	Binlog   string `yaml:"binlog"`
	File     string `yaml:"file"`
	Position uint64 `yaml:"position"`
	GTID     string `yaml:"gtid"`
}

// checkBinlog checks the coordinates of the binary log that mysql-ftwrl writes: binlog
// off alone, or binlog on with the file and the position. A field that it does not write
// is of another version.
func checkBinlog(ctx context.Context, path string) error {
	data, err := readText(ctx, path)
	if err != nil {
		return err
	}
	var fields map[string]any
	if err := yaml.Load(data, &fields); err != nil {
		return err
	}
	for name := range fields {
		switch name {
		case "binlog", "file", "position", "gtid":
		default:
			return fmt.Errorf("%w: field %q", ErrUnsupported, name)
		}
	}
	var s binlogStatus
	if err := yaml.Load(data, &s); err != nil {
		return err
	}
	switch {
	case s.Binlog == "off" && len(fields) == 1:
		return nil
	case s.Binlog == "on" && s.File != "" && s.Position > 0:
		return nil
	}
	return errBinlog
}

// mysqlDumpLayout is the layout of the sources mysqldump and mariadb-dump: <db>.sql, the
// globals _globals.sql and the file of mysql-ftwrl. The name of a database never starts
// with "_", the encoding of names escapes it.
func mysqlDumpLayout(rel string, dir bool) (string, string) {
	switch {
	case dir || strings.Contains(rel, "/"):
		return "", ""
	case rel == "_globals.sql":
		return rel, KindMySQLGlobals
	case rel == binlogFile:
		return rel, KindMySQLBinlog
	case strings.HasSuffix(rel, ".sql"):
		return rel, KindMySQLPlain
	}
	return "", ""
}

// mysqlBackupLayout is the layout of the sources xtrabackup and mariadb-backup: the
// stream backup.xbstream or backup.mbstream or the directory backup, and the file of
// mysql-ftwrl. The name of a stream tells its format, so a stream left by a source of
// the other type is checked in its own format.
func mysqlBackupLayout(rel string, dir bool) (string, string) {
	first, _, nested := strings.Cut(rel, "/")
	switch {
	case first == "backup" && (nested || dir):
		return first, KindMySQLBackup
	case nested || dir:
		return "", ""
	case rel == "backup.xbstream":
		return rel, KindMySQLXbstream
	case rel == "backup.mbstream":
		return rel, KindMySQLMbstream
	case rel == binlogFile:
		return rel, KindMySQLBinlog
	}
	return "", ""
}
