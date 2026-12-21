// cspell:ignore mongoconn mongodump mongoexport TLSCA

// Package mongoconn holds the connection fields of the MongoDB sources and of the
// freezer provider: their defaults, checks and warnings, and Build, which turns them
// with the resolved secrets into the options of mongodump and mongoexport and into a
// connection string for the log without secrets, and Open, which opens a client of the
// driver with the same options, directly or through the transport of the target, and
// gives the version of the server and the lists of its databases and collections.
package mongoconn

import (
	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/secret"
)

// Values of through and the defaults of the fields.
const (
	ThroughTunnel         = "tunnel"
	ThroughDirect         = "direct"
	DefaultHost           = "127.0.0.1:27017" // DevSkim: ignore DS162092
	DefaultAuthDB         = "admin"
	DefaultReadPreference = "secondary"
)

// AppName is the application name that the connections report to the server.
var AppName = project.Name

// Config is the connection fields that a type of a source or a freezer provider embeds
// with yaml:",inline". A nil pointer or slice means that the key is absent or null, and
// the default applies; an empty string is kept as a value. An empty uri or password
// means none. uri excludes every other field but through. through has no default here:
// it follows the transport of the target, which Build gets. Config has no MarshalYAML
// and no UnmarshalYAML: the outer type would get them.
type Config struct {
	Hosts          []string   `yaml:"hosts,omitempty"`
	URI            secret.Ref `yaml:"uri,omitempty"`
	ReplicaSet     *string    `yaml:"replica_set,omitempty"`
	Through        *string    `yaml:"through,omitempty"`
	User           *string    `yaml:"user,omitempty"`
	Password       secret.Ref `yaml:"password,omitempty"`
	AuthDB         *string    `yaml:"auth_db,omitempty"`
	TLS            *bool      `yaml:"tls,omitempty"`
	TLSCA          *string    `yaml:"tls_ca,omitempty"`
	ReadPreference *string    `yaml:"read_preference,omitempty"`
}

// Effective returns the fields with the defaults of hosts, auth_db, tls and
// read_preference set when uri is empty; with uri the fields stay as they are, since uri
// carries them. through stays as it is. MarshalYAML of the outer type shows it.
func (c Config) Effective() Config {
	if c.URI != "" {
		return c
	}
	e := c
	if c.Hosts == nil {
		e.Hosts = []string{DefaultHost}
	}
	e.AuthDB = valueOr(c.AuthDB, DefaultAuthDB)
	e.TLS = valueOr(c.TLS, false)
	e.ReadPreference = valueOr(c.ReadPreference, DefaultReadPreference)
	return e
}

// valueOr returns p, or a pointer to def when p is nil.
func valueOr[T any](p *T, def T) *T {
	if p != nil {
		return p
	}
	return &def
}
