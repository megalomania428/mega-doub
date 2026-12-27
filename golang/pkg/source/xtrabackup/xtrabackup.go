// cspell:ignore dbsource mariadb mbstream mysqlconn tmpfs xbstream xtrabackup

// Package xtrabackup is the source types xtrabackup and mariadb-backup: the program of
// the name of the type copies the data of a MySQL or a MariaDB server on the side of the
// data into one stream, which the source keeps as a file or unpacks into a directory, or
// with mode target_dir into a temporary directory on the target, which rsync brings into
// a directory of the copy.
package xtrabackup

import (
	"sync"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
	"github.com/megalomania428/mega-doub/pkg/source/dbsource"
	"github.com/megalomania428/mega-doub/pkg/xbstream"
)

// Names of the source types, which are also the names of their programs: xtrabackup
// serves MySQL, mariadb-backup serves MariaDB.
const (
	TypeMySQL   = "xtrabackup"
	TypeMariaDB = "mariadb-backup"
)

// Values of mode.
const (
	ModeStream    = "stream"
	ModeTargetDir = "target_dir"
)

// Values of --stream of the programs, which are also the extensions of the files of the
// streams.
const (
	streamMySQL   = "xbstream"
	streamMariaDB = "mbstream"
)

// defaultRemoteTmp is the default of remote_tmp: unlike /tmp it is no tmpfs on common
// systems, and it survives a reboot.
const defaultRemoteTmp = "/var/tmp"

// Config is the configuration of an xtrabackup or a mariadb-backup source; the type of
// the base tells which one. A nil pointer or list means that the key is absent or null,
// and the default applies.
type Config struct {
	config.SourceBase `yaml:",inline"`
	mysqlconn.Config  `yaml:",inline"`
	// Mode is stream or target_dir, stream by default.
	Mode *string `yaml:"mode,omitempty"`
	// Unpack unpacks the stream into a directory instead of a file, false by default.
	Unpack *bool `yaml:"unpack,omitempty"`
	// Prepare runs --prepare on the copy of target_dir before rsync, false by default.
	Prepare *bool `yaml:"prepare,omitempty"`
	// RemoteTmp is the directory of the target under which target_dir makes the
	// temporary directory of the copy, /var/tmp by default.
	RemoteTmp *string `yaml:"remote_tmp,omitempty"`
	// Parallel is the value of --parallel of the program, 1 by default.
	Parallel *int `yaml:"parallel,omitempty"`
	// Args are more options of the program, none by default.
	Args []string `yaml:"args,omitempty"`
}

// HoldsControl tells that a source of mode target_dir holds a control session of an ssh
// target for its whole run: the shell that owns the temporary directory.
func (c Config) HoldsControl() bool {
	return c.Mode != nil && *c.Mode == ModeTargetDir
}

// shown is the form of Config in config show; args has no omitempty, so the key is always
// shown. Prepare and RemoteTmp are set only with target_dir: with stream they are
// problems of Validate.
type shown struct {
	dbsource.Base[mysqlconn.Config] `yaml:",inline"`
	Mode                            string   `yaml:"mode"`
	Unpack                          bool     `yaml:"unpack"`
	Prepare                         *bool    `yaml:"prepare,omitempty"`
	RemoteTmp                       *string  `yaml:"remote_tmp,omitempty"`
	Parallel                        int      `yaml:"parallel"`
	Args                            []string `yaml:"args"`
}

// MarshalYAML gives config show the effective values of mode, unpack, prepare and
// remote_tmp of target_dir, parallel and args of newSource and of the connection fields,
// so its output loads to the same source.
func (c Config) MarshalYAML() (any, error) {
	s := newSource(c)
	out := shown{Base: dbsource.Show(c.SourceBase, c.Config), Mode: s.mode,
		Unpack: s.unpack, Parallel: s.parallel, Args: s.args}
	if s.mode == ModeTargetDir {
		out.Prepare, out.RemoteTmp = &s.prepare, &s.remoteTmp
	}
	return out, nil
}

var onceMySQL, onceMariaDB sync.Once

// Register registers the source types xtrabackup and mariadb-backup in the configuration
// and in the source registry; the calls after the first one do nothing, both registries
// panic on a repeated type.
func Register() {
	dbsource.Register(&onceMySQL, TypeMySQL, newSource)
	dbsource.Register(&onceMariaDB, TypeMariaDB, newSource)
}

// Source copies the data of the server of its connection fields.
type Source struct {
	id        string
	program   string
	family    mysqlconn.Family
	format    xbstream.Format
	stream    string // value of --stream and extension of the file of the stream
	conn      mysqlconn.Config
	mode      string
	unpack    bool
	prepare   bool
	remoteTmp string
	parallel  int
	args      []string
}

// newSource applies the defaults to the configuration c. The type mariadb-backup gives
// the program mariadb-backup of the family MariaDB; any other type, xtrabackup included,
// gives the program xtrabackup of the family MySQL.
func newSource(c Config) *Source {
	s := &Source{
		id:        c.ID,
		program:   TypeMySQL,
		family:    mysqlconn.FamilyMySQL,
		format:    xbstream.Percona,
		stream:    streamMySQL,
		conn:      c.Config,
		mode:      valueOr(c.Mode, ModeStream),
		unpack:    valueOr(c.Unpack, false),
		prepare:   valueOr(c.Prepare, false),
		remoteTmp: valueOr(c.RemoteTmp, defaultRemoteTmp),
		parallel:  valueOr(c.Parallel, 1),
		args:      append([]string{}, c.Args...),
	}
	if c.Type == TypeMariaDB {
		s.program, s.family = TypeMariaDB, mysqlconn.FamilyMariaDB
		s.format, s.stream = xbstream.MariaDB, streamMariaDB
	}
	return s
}

// valueOr returns *p, or def when p is nil.
func valueOr[T any](p *T, def T) T {
	if p != nil {
		return *p
	}
	return def
}

// ID returns the identifier of the source.
func (s *Source) ID() string {
	return s.id
}
