// cspell:ignore capath ciphersuites crlpath fips fplist getopt gtid mariadb mysqld
// cspell:ignore mysqldump tuwj zstd

// Package mysqldump is documented in mysqldump.go.
package mysqldump

import (
	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/dump"
)

// mysqlOptions are the options of mysqldump 8.4 and 9.7. An option with an optional
// argument takes its value only after =, so it is out of LongWithArg.
//
// The forbidden ones are those that mega-doub sets, change the server or write outside
// the file of the database.
var mysqlOptions = dump.Options{
	ShortWithArg:   "hPrSTuw",
	ForbiddenShort: "hPSupBArTFx#?V",
	LongWithArg: []string{"bind-address", "character-sets-dir", "compatible",
		"compression-algorithms", "default-auth", "default-character-set",
		"defaults-extra-file", "defaults-file", "defaults-group-suffix", "exclude-user",
		"fields-enclosed-by", "fields-escaped-by", "fields-optionally-enclosed-by",
		"fields-terminated-by", "host", "ignore-error", "ignore-table", "include-user",
		"init-command", "init-command-add", "lines-terminated-by", "log-error",
		"login-path", "max-allowed-packet", "mysqld-long-query-time", "net-buffer-length",
		"plugin-dir", "port", "protocol", "result-file", "server-public-key-path",
		"socket", "ssl-ca", "ssl-capath", "ssl-cert", "ssl-cipher", "ssl-crl",
		"ssl-crlpath", "ssl-fips-mode", "ssl-key", "ssl-mode", "ssl-session-data", "tab",
		"tls-ciphersuites", "tls-sni-servername", "tls-version", "user", "where",
		"zstd-compression-level"},
	LongWithoutArg: []string{"compress"},
	ForbiddenLong: []string{"host", "port", "socket", "protocol", "user", "password",
		"password1", "password2", "password3", "login-path", "no-login-paths",
		"defaults-file", "defaults-extra-file", "defaults-group-suffix", "no-defaults",
		"print-defaults", "databases", "all-databases", "result-file", "tab", "dump-date",
		"set-gtid-purged", "flush-logs", "master-data", "source-data", "dump-slave",
		"dump-replica", "delete-master-logs", "delete-source-logs", "init-command",
		"init-command-add", "bind-address", "lock-all-tables", "users", "include-user",
		"exclude-user", "debug", "log-error", "help", "version"},
	MyGetopt: true,
}

// mariadbOptions are the options of mariadb-dump 10.11, 11.4 and 11.8, built as
// mysqlOptions.
var mariadbOptions = dump.Options{
	ShortWithArg:   "hPrSTuwjD",
	ForbiddenShort: "hPSupBArTDFx#?V",
	LongWithArg: []string{"as-of", "character-sets-dir", "compatible", "default-auth",
		"default-character-set", "defaults-extra-file", "defaults-file",
		"defaults-group-suffix", "dir", "fields-enclosed-by", "fields-escaped-by",
		"fields-optionally-enclosed-by", "fields-terminated-by", "host", "ignore-database",
		"ignore-table", "ignore-table-data", "lines-terminated-by", "log-error",
		"max-allowed-packet", "max-statement-time", "net-buffer-length", "parallel",
		"plugin-dir", "port", "protocol", "result-file", "socket", "ssl-ca", "ssl-capath",
		"ssl-cert", "ssl-cipher", "ssl-crl", "ssl-crlpath", "ssl-fp", "ssl-fplist",
		"ssl-key", "system", "tab", "tls-version", "user", "where"},
	LongWithoutArg: []string{"ssl"},
	ForbiddenLong: []string{"host", "port", "socket", "protocol", "user", "password",
		"defaults-file", "defaults-extra-file", "defaults-group-suffix", "no-defaults",
		"print-defaults", "databases", "all-databases", "ignore-database", "result-file",
		"tab", "dir", "dump-date", "flush-logs", "master-data", "dump-slave",
		"delete-master-logs", "lock-all-tables", "system", "debug", "log-error", "help",
		"version"},
	MyGetopt: true,
}

// optionsOf returns the tables of the program of the type typ: those of mariadb-dump for
// it, those of mysqldump for any other type.
func optionsOf(typ string) dump.Options {
	if typ == TypeMariaDB {
		return mariadbOptions
	}
	return mysqlOptions
}

// Validate checks the connection fields and then the fields of the source in the order
// of the schema, one problem per path.
func (c Config) Validate() []config.Problem {
	problems := append(c.Config.Validate(),
		dump.CheckSelection(c.DatabasesInclude, c.DatabasesExclude, c.Parallel)...)
	if c.Globals != nil && *c.Globals {
		problems = append(problems,
			config.Problem{Path: "globals", Message: "true is not supported yet"})
	}
	return append(problems, dump.CheckArgs("args", c.Args, optionsOf(c.Type))...)
}
