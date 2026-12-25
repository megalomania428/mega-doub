// cspell:ignore mariadb mysqlconn mysqld

// Package mysqlconn holds the connection fields of the MySQL and MariaDB sources and of
// the freezer provider: their defaults, checks, warnings and the command of a program,
// which gets the password through a pipe.
package mysqlconn

import "github.com/megalomania428/mega-doub/pkg/secret"

// Values of run_on and client and the defaults of the fields.
const (
	RunOnTarget  = "target"
	RunOnLocal   = "local"
	ClientMysql  = "mysql"
	ClientDriver = "driver"
	DefaultHost  = "/var/run/mysqld/mysqld.sock"
	DefaultPort  = 3306
)

// Config is the connection fields. A source or a provider type embeds it with
// yaml:",inline" and gets its Validate and Warnings. Config has no MarshalYAML and no
// UnmarshalYAML: the outer type would get them.
type Config struct {
	// A nil pointer means an absent or null key, and the default applies; an empty string
	// and 0 are kept as values.
	BinDir *string `yaml:"bin_dir,omitempty"`
	// A host that starts with / is the path of a socket.
	Host *string `yaml:"host,omitempty"`
	Port *int    `yaml:"port,omitempty"`
	User *string `yaml:"user,omitempty"`
	// An empty password means none.
	Password     secret.Ref `yaml:"password,omitempty"`
	DefaultsFile *string    `yaml:"defaults_file,omitempty"`
	RunOn        *string    `yaml:"run_on,omitempty"`
	RunAs        *string    `yaml:"run_as,omitempty"`
	Client       *string    `yaml:"client,omitempty"`
}

// Effective returns the fields with the defaults of host, port, run_on and client set;
// the other fields stay as they are. MarshalYAML of the outer type shows it.
func (c Config) Effective() Config {
	if c.Host == nil {
		c.Host = ptr(DefaultHost)
	}
	if c.Port == nil {
		c.Port = ptr(DefaultPort)
	}
	if c.RunOn == nil {
		c.RunOn = ptr(RunOnTarget)
	}
	if c.Client == nil {
		c.Client = ptr(ClientMysql)
	}
	return c
}

// ptr returns a pointer to a copy of v.
func ptr[T any](v T) *T {
	return &v
}
