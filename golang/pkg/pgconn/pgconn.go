// cspell:ignore libpq pgconn pgx psql sslmode

// Package pgconn holds the connection fields of the PostgreSQL sources and of the
// freezer provider: their defaults and checks, the command of a PostgreSQL program with
// the PG environment and the connection string of libpq for a pipe. Place runs the
// programs of a source at its run_on, on the target or on the host of mega-doub through
// a tunnel via the target, and its Client lists the databases and reads the version of
// the server with psql or pgx.
package pgconn

import (
	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// Values of run_on and client and the defaults of the fields.
const (
	RunOnTarget = "target"
	RunOnLocal  = "local"
	ClientPsql  = "psql"
	ClientPgx   = "pgx"
	DefaultHost = "/var/run/postgresql"
	DefaultPort = 5432
)

// AppName is the application name that the programs and the clients report to the
// server.
var AppName = project.Name

// Config is the connection fields that a type of a source or a freezer provider embeds
// with yaml:",inline". A nil pointer means that the key is absent or null, and the
// default applies; an empty string and 0 are kept as values. An empty password means no
// password. Config has no MarshalYAML and no UnmarshalYAML: the outer type would get
// them.
type Config struct {
	BinDir   *string    `yaml:"bin_dir,omitempty"`
	Host     *string    `yaml:"host,omitempty"`
	Port     *int       `yaml:"port,omitempty"`
	User     *string    `yaml:"user,omitempty"`
	Password secret.Ref `yaml:"password,omitempty"`
	SSLMode  *string    `yaml:"sslmode,omitempty"`
	RunOn    *string    `yaml:"run_on,omitempty"`
	RunAs    *string    `yaml:"run_as,omitempty"`
	Client   *string    `yaml:"client,omitempty"`
}

// Effective returns the fields with the defaults of host, port, run_on and client set;
// the other fields stay as they are. MarshalYAML of the outer type shows it.
func (c Config) Effective() Config {
	e := c
	e.Host = valueOr(c.Host, DefaultHost)
	e.Port = valueOr(c.Port, DefaultPort)
	e.RunOn = valueOr(c.RunOn, RunOnTarget)
	e.Client = valueOr(c.Client, ClientPsql)
	return e
}

// valueOr returns p, or a pointer to def when p is nil.
func valueOr[T any](p *T, def T) *T {
	if p != nil {
		return p
	}
	return &def
}
