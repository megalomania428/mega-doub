// cspell:ignore autoextend binlog capath ciphersuites crlpath datadir fplist ftwrl innodb
// cspell:ignore lsndir mariadb mysqlconn rocksdb shtu sptuv tablespaces tmpdir
// cspell:ignore xtrabackup zstd

// Package xtrabackup is documented in xtrabackup.go.
package xtrabackup

import (
	"path"
	"slices"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// Messages of Validate.
const (
	msgLocal      = "local is not supported: the program reads the data directory"
	msgMode       = "must be one of " + ModeStream + ", " + ModeTargetDir
	msgUnpack     = "is allowed only with mode: " + ModeStream
	msgTargetOnly = "is allowed only with mode: " + ModeTargetDir
	msgRemoteTmp  = "must be an absolute path without NUL and line breaks"
	msgParallel   = "must be 1 or more"
	msgLocalhost  = localhost + // DevSkim: ignore DS162092
		" makes xtrabackup connect through its default socket: set the path of the " +
		"socket or an address such as " + loopback
)

// msgTargetAuth is the problem of target_dir on an ssh target without the auth agent or
// key: rsync goes through OpenSSH.
const msgTargetAuth = ModeTargetDir + " over ssh needs auth agent or key of the target"

// localhost is the host that xtrabackup takes for its default socket without
// --protocol, loopback an address of TCP instead.
const (
	localhost = "localhost" // DevSkim: ignore DS162092
	loopback  = "127.0.0.1" // DevSkim: ignore DS162092
)

// mysqlOptions are the options of xtrabackup 8.4 and 9.7. An option with an optional
// argument takes its value only after =, so it is out of LongWithArg.
//
// The forbidden ones are those that mega-doub sets, those of the connection, of other
// operations than a full backup, of compression and encryption, those that change the
// server or bypass the check of its version and those that write outside the stream.
var mysqlOptions = dump.Options{
	ShortWithArg:   "HPShtu",
	ForbiddenShort: "HPSptuv?",
	LongWithArg: []string{"backup-incremental-base", "backup-lock-retry-count",
		"backup-lock-timeout", "compress-chunk-size", "compress-threads",
		"compress-zstd-level", "databases", "databases-exclude", "databases-file",
		"datadir", "debug-sleep-before-unlock", "debug-sync", "decrypt",
		"defaults-extra-file", "defaults-file", "defaults-group", "defaults-group-suffix",
		"dump-innodb-buffer-pool-pct", "dump-innodb-buffer-pool-timeout", "encrypt",
		"encrypt-chunk-size", "encrypt-key", "encrypt-key-file", "encrypt-threads",
		"extra-lsndir", "fifo-dir", "fifo-streams", "fifo-timeout", "ftwrl-wait-query-type",
		"ftwrl-wait-threshold", "ftwrl-wait-timeout", "history-host", "history-port",
		"history-socket", "history-ssl-ca", "history-ssl-capath", "history-ssl-cert",
		"history-ssl-key", "history-ssl-mode", "history-user", "host",
		"incremental-basedir", "incremental-dir", "incremental-history-name",
		"incremental-history-uuid", "incremental-lsn", "innodb-autoextend-increment",
		"innodb-buffer-pool-filename", "innodb-buffer-pool-size",
		"innodb-checksum-algorithm", "innodb-data-file-path", "innodb-data-home-dir",
		"innodb-directories", "innodb-flush-method", "innodb-force-recovery",
		"innodb-log-block-size", "innodb-log-buffer-size", "innodb-log-file-size",
		"innodb-log-files-in-group", "innodb-log-group-home-dir",
		"innodb-max-dirty-pages-pct", "innodb-open-files", "innodb-page-size",
		"innodb-read-io-threads", "innodb-redo-log-capacity", "innodb-undo-directory",
		"innodb-undo-tablespaces", "innodb-write-io-threads", "kill-long-queries-timeout",
		"kill-long-query-type", "lock-ddl-timeout", "log-bin-index", "log-copy-interval",
		"login-path", "open-files-limit", "page-tracking-merge-gap", "parallel",
		"plugin-load", "port", "prepare-incremental-from-dir", "rebuild-threads",
		"redo-log-arch-dir", "rocksdb-checkpoint-max-age", "rocksdb-checkpoint-max-count",
		"rocksdb-datadir", "rocksdb-wal-dir", "safe-slave-backup-timeout", "server-id",
		"server-public-key-path", "socket", "ssl-ca", "ssl-capath", "ssl-cert",
		"ssl-cipher", "ssl-crl", "ssl-crlpath", "ssl-fips-mode", "ssl-key", "ssl-mode",
		"ssl-session-data", "tables", "tables-exclude", "tables-file", "target-dir",
		"temp-tablespaces-dir", "throttle", "tls-ciphersuites", "tls-sni-servername",
		"tls-version", "tmpdir", "to-archived-lsn", "use-free-memory-pct", "use-memory",
		"user", "xtrabackup-plugin-dir"},
	LongWithoutArg: []string{"innodb", "lock-ddl", "page-tracking"},
	ForbiddenLong: []string{"backup", "stream", "target-dir", "extra-lsndir", "tmpdir",
		"fifo-dir", "fifo-streams", "fifo-timeout", "parallel", "host", "port", "socket",
		"protocol", "user", "password", "defaults-file", "defaults-extra-file",
		"defaults-group", "defaults-group-suffix", "no-defaults", "print-defaults",
		"login-path", "no-login-paths", "prepare", "prepare-incremental-from-dir",
		"apply-log-only", "apply-redo-only", "export", "copy-back", "move-back", "rsync",
		"incremental-basedir", "incremental-dir", "incremental-force-scan",
		"incremental-history-name", "incremental-history-uuid", "incremental-lsn",
		"backup-incremental-base", "compress", "compress-chunk-size", "compress-threads",
		"compress-zstd-level", "decompress", "encrypt", "encrypt-chunk-size",
		"encrypt-key", "encrypt-key-file", "encrypt-threads", "decrypt", "transition-key",
		"generate-new-master-key", "generate-transition-key", "history", "history-host",
		"history-password", "history-port", "history-socket", "history-ssl-ca",
		"history-ssl-capath", "history-ssl-cert", "history-ssl-key", "history-ssl-mode",
		"history-user", "register-redo-log-consumer", "kill-long-queries-timeout",
		"kill-long-query-type", "safe-slave-backup", "safe-slave-backup-timeout",
		"dump-innodb-buffer-pool", "dump-innodb-buffer-pool-pct",
		"dump-innodb-buffer-pool-timeout", "no-server-version-check", "no-version-check",
		"log-bin", "log-bin-index", "log", "debug", "debug-sync", "debug-sleep-before-unlock",
		"core-file", "page-tracking", "redo-log-arch-dir", "help", "version"},
	MyGetopt: true,
}

// mariadbOptions are the options of mariadb-backup 10.11, 11.4 and 11.8, built as
// mysqlOptions. no-lock is forbidden as well: without the locks the copy misses DDL and
// applies the log of DDL of an earlier copy, see lockMark.
var mariadbOptions = dump.Options{
	ShortWithArg:   "HPShtu",
	ForbiddenShort: "HPSptuv?",
	LongWithArg: []string{"aria-log-dir-path", "compress-chunk-size", "compress-threads",
		"databases", "databases-exclude", "databases-file", "datadir",
		"defaults-extra-file", "defaults-file", "defaults-group", "defaults-group-suffix",
		"extra-lsndir", "ftwrl-wait-query-type", "ftwrl-wait-threshold",
		"ftwrl-wait-timeout", "host", "incremental-basedir", "incremental-dir",
		"incremental-history-name", "incremental-history-uuid", "incremental-lsn",
		"innodb-autoextend-increment", "innodb-buffer-pool-filename",
		"innodb-checksum-algorithm", "innodb-compression-level", "innodb-data-file-path",
		"innodb-data-home-dir", "innodb-file-io-threads", "innodb-flush-method",
		"innodb-linux-aio", "innodb-log-buffer-size", "innodb-log-file-size",
		"innodb-log-group-home-dir", "innodb-log-write-ahead-size",
		"innodb-max-dirty-pages-pct", "innodb-page-size", "innodb-read-io-threads",
		"innodb-undo-directory", "innodb-undo-tablespaces", "innodb-write-io-threads",
		"kill-long-queries-timeout", "kill-long-query-type", "log-copy-interval",
		"open-files-limit", "parallel", "password", "plugin-dir", "port", "protocol",
		"rocksdb-datadir", "safe-slave-backup-timeout", "socket", "ssl-ca", "ssl-capath",
		"ssl-cert", "ssl-cipher", "ssl-crl", "ssl-crlpath", "ssl-fp", "ssl-fplist",
		"ssl-key", "startup-wait-timeout", "stream", "tables", "tables-exclude",
		"tables-file", "target-dir", "throttle", "tls-version", "tmpdir", "use-memory",
		"user"},
	LongWithoutArg: []string{"innodb", "ssl"},
	ForbiddenLong: []string{"backup", "stream", "target-dir", "extra-lsndir", "tmpdir",
		"parallel", "host", "port", "socket", "protocol", "user", "password",
		"defaults-file", "defaults-extra-file", "defaults-group", "defaults-group-suffix",
		"no-defaults", "print-defaults", "login-path", "no-login-paths", "prepare",
		"apply-log", "export", "copy-back", "move-back", "rsync", "incremental-basedir",
		"incremental-dir", "incremental-force-scan", "incremental-history-name",
		"incremental-history-uuid", "incremental-lsn", "compress", "compress-chunk-size",
		"compress-threads", "decompress", "encrypted-backup", "history",
		"kill-long-queries-timeout", "kill-long-query-type", "safe-slave-backup",
		"safe-slave-backup-timeout", "no-lock", "no-version-check", "log-bin", "log", "debug",
		"debug-sync", "debug-sleep-before-unlock", "core-file", "help", "version"},
	MyGetopt: true,
}

// optionsOf returns the tables of the program of the type typ: those of mariadb-backup
// for it, those of xtrabackup for any other type.
func optionsOf(typ string) dump.Options {
	if typ == TypeMariaDB {
		return mariadbOptions
	}
	return mysqlOptions
}

// Validate checks the connection fields and then the fields of the source in the order
// of the schema, one problem per path.
func (c Config) Validate() []config.Problem {
	problems := c.Config.Validate()
	if c.RunOn != nil && *c.RunOn == mysqlconn.RunOnLocal {
		problems = append(problems, config.Problem{Path: "run_on", Message: msgLocal})
	}
	if c.Type != TypeMariaDB && c.Host != nil &&
		strings.EqualFold(*c.Host, localhost) { // DevSkim: ignore DS162092
		problems = append(problems, config.Problem{Path: "host", Message: msgLocalhost})
	}
	mode := ModeStream
	if c.Mode != nil {
		mode = *c.Mode
	}
	if mode != ModeStream && mode != ModeTargetDir {
		problems = append(problems, config.Problem{Path: "mode", Message: msgMode})
	}
	if c.Unpack != nil && *c.Unpack && mode == ModeTargetDir {
		problems = append(problems, config.Problem{Path: "unpack", Message: msgUnpack})
	}
	if c.Prepare != nil && mode == ModeStream {
		problems = append(problems, config.Problem{Path: "prepare", Message: msgTargetOnly})
	}
	switch {
	case c.RemoteTmp == nil:
	case mode == ModeStream:
		problems = append(problems, config.Problem{Path: "remote_tmp",
			Message: msgTargetOnly})
	case !path.IsAbs(*c.RemoteTmp) || strings.ContainsAny(*c.RemoteTmp, "\x00\r\n"):
		problems = append(problems, config.Problem{Path: "remote_tmp",
			Message: msgRemoteTmp})
	}
	if c.Parallel != nil && *c.Parallel < 1 {
		problems = append(problems, config.Problem{Path: "parallel", Message: msgParallel})
	}
	return append(problems, dump.CheckArgs("args", c.Args, optionsOf(c.Type))...)
}

// ValidateTarget checks the rule of target_dir that needs the settings of the target:
// rsync goes through OpenSSH, which has no password of mega-doub.
func (c Config) ValidateTarget(target *config.TargetSettings) []config.Problem {
	if c.Mode == nil || *c.Mode != ModeTargetDir || target.Transport != "ssh" ||
		slices.Contains(target.Auth, "agent") || slices.Contains(target.Auth, "key") {
		return nil
	}
	return []config.Problem{{Path: "mode", Message: msgTargetAuth}}
}
