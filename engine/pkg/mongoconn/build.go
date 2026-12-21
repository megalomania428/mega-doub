// cspell:ignore mongoconn connstring readpref mongodump mongoexport gomaxprocs gssapi
// cspell:ignore SSLCA TLSCA DBSRV

// Package mongoconn is documented in mongoconn.go.
package mongoconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mongodb/mongo-tools/common/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/tag"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Connection options that options.New of mongo-tools takes from the defaults of its
// flags: the dial timeout in seconds, the keep alive in seconds and no compression.
const (
	dialTimeout         = 3
	tcpKeepAliveSeconds = 30
	noCompressors       = "none"
)

// Errors of Build. They hold no value of a field or a secret and no text of the driver,
// which may quote a part of the connection string.
var (
	errKind      = errors.New("transport kind must be local or ssh")
	errNoSecrets = errors.New("secret resolver is required for password and uri")
	errHosts     = errors.New("hosts " + msgInvalidURI)
	errScheme    = errors.New("uri " + msgScheme)
	errSRVTunnel = errors.New(msgSRVTunnel)
	errReadPref  = errors.New("uri has an invalid read preference")
)

// Option sets a parameter of Build and Open.
type Option func(*buildOptions)

// buildOptions are the parameters of Build and Open.
type buildOptions struct {
	secrets secret.Resolver
	target  transport.Transport
	log     *slog.Logger
}

// newBuildOptions returns the parameters that opts set; a nil option sets none.
func newBuildOptions(opts []Option) buildOptions {
	var o buildOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// WithSecrets sets the resolver of password and uri. Build needs it when one is set.
func WithSecrets(r secret.Resolver) Option {
	return func(o *buildOptions) { o.secrets = r }
}

// Built is what Build makes of the fields for one target.
type Built struct {
	// Tool is the options of mongodump and mongoexport. Its connection string holds no
	// user info: the user and the password are in Tool.Auth and, for MONGODB-AWS and
	// MONGODB-OIDC only, in the fields of the parsed connection string.
	Tool *options.ToolOptions
	// Through is the effective way of the connections: the field, or tunnel for the
	// transport ssh and direct for local without it.
	Through string
	// ReadPreference is the mode of the read preference: read_preference, the
	// readPreference of uri or the default. mongodump takes it from its InputOptions.
	ReadPreference string
	// Address is the connection string for the log: the scheme, the user, the hosts and
	// the parameters authSource, replicaSet, tls and readPreference, never a secret.
	Address string
	// masks are the secrets of the fields: the password, or the value of uri and the
	// password in it. The errors of a Server hide them.
	masks []string
}

// Build makes the options of the mongo-tools programs for a target with the transport
// kind, transport.KindLocal or transport.KindSSH, without options.New and without
// parsing arguments, so it neither changes GOMAXPROCS nor reads a terminal. The fields
// are expected to pass Validate; a uri from a reference is checked here as Validate
// checks a plain one. WithSecrets is required with password or uri.
func (c Config) Build(ctx context.Context, kind string, opts ...Option) (*Built, error) {
	if kind != transport.KindLocal && kind != transport.KindSSH {
		return nil, errKind
	}
	o := newBuildOptions(opts)
	through := ThroughDirect
	switch {
	case c.Through != nil:
		through = *c.Through
	case kind == transport.KindSSH:
		through = ThroughTunnel
	}
	if c.URI != "" {
		value, err := o.resolve(ctx, c.URI, "uri")
		if err != nil {
			return nil, err
		}
		return fromURI(value, through)
	}
	return c.fromFields(ctx, o, through)
}

// resolve returns the value of the reference ref of the field name.
func (o buildOptions) resolve(ctx context.Context, ref secret.Ref,
	name string) (string, error) {
	if o.secrets == nil {
		return "", errNoSecrets
	}
	v, err := o.secrets.Resolve(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", name, err)
	}
	return v.Reveal(), nil
}

// fromFields builds the options of the fields without uri.
func (c Config) fromFields(ctx context.Context, o buildOptions,
	through string) (*Built, error) {
	e := c.Effective()
	tool := newToolOptions()
	conn := connstring.SchemeMongoDB + "://" + strings.Join(e.Hosts, ",") + "/"
	addr := logAddress{scheme: connstring.SchemeMongoDB, hosts: e.Hosts, tls: *e.TLS,
		readPreference: *e.ReadPreference}
	if c.ReplicaSet != nil {
		tool.ReplicaSetName = *c.ReplicaSet
		addr.replicaSet = *c.ReplicaSet
		conn += "?" + url.Values{"replicaSet": {*c.ReplicaSet}}.Encode()
	}
	cs, err := connstring.ParseAndValidate(conn)
	if err != nil {
		return nil, errHosts
	}
	tool.URI = &options.URI{ConnectionString: conn, ConnString: cs}
	tool.Direct = c.ReplicaSet == nil
	if c.User != nil {
		password := ""
		if c.Password != "" {
			if password, err = o.resolve(ctx, c.Password, "password"); err != nil {
				return nil, err
			}
		}
		tool.Auth = &options.Auth{Username: *c.User, Password: password,
			Source: *e.AuthDB}
		addr.user, addr.authSource = *c.User, *e.AuthDB
	}
	tool.UseSSL = *e.TLS
	if c.TLSCA != nil {
		tool.SSLCAFile = *c.TLSCA
	}
	mode, err := readpref.ModeFromString(*e.ReadPreference)
	if err != nil {
		return nil, errReadPref
	}
	if tool.ReadPreference, err = readpref.New(mode); err != nil {
		return nil, errReadPref
	}
	return &Built{Tool: tool, Through: through, ReadPreference: *e.ReadPreference,
		Address: addr.String(), masks: secretMasks(tool.Password)}, nil
}

// fromURI builds the options of the resolved uri value. The connection string keeps
// every parameter of value, those with secrets that configureClient of mongo-tools
// reads from it included, but not the user info.
func fromURI(value, through string) (*Built, error) {
	parts, ok := splitURI(value)
	if !ok {
		return nil, errScheme
	}
	if parts.scheme == connstring.SchemeMongoDBSRV && through == ThroughTunnel {
		return nil, errSRVTunnel
	}
	cs, msg := parseURI(value, parts)
	if msg != "" {
		return nil, errors.New("uri " + msg)
	}
	rp, err := uriReadPref(cs)
	if err != nil {
		return nil, err
	}
	// configureClient of mongo-tools builds the read preference again from the parsed
	// connection string when it has tags or maxStalenessSeconds, so it gets the mode.
	mode := rp.Mode().String()
	cs.ReadPreference = mode
	tool := newToolOptions()
	user, password := cs.Username, cs.Password
	if user != "" || cs.AuthMechanism != "" {
		tool.Auth = &options.Auth{Username: user, Password: cs.Password,
			Source: cs.AuthSource, Mechanism: cs.AuthMechanism}
	}
	cs.Original = parts.scheme + "://" + parts.rest
	// configureClient takes the credentials of MONGODB-AWS and MONGODB-OIDC from the
	// parsed connection string only, so they stay there, but never in its text.
	if !slices.Contains(userInfoMechanisms, strings.ToUpper(cs.AuthMechanism)) {
		cs.Username, cs.UsernameSet, cs.Password, cs.PasswordSet = "", false, "", false
	}
	tool.URI = &options.URI{ConnectionString: cs.Original, ConnString: cs}
	tool.ReplicaSetName = cs.ReplicaSet
	// As NormalizeOptionsAndURI of mongo-tools: direct without a replica set or when the
	// connection string asks for it, but never when load balanced.
	tool.Direct = cs.DirectConnection || cs.Connect == connstring.SingleConnect
	if !cs.LoadBalanced {
		tool.Direct = cs.ReplicaSet == "" || tool.Direct
	}
	tool.UseSSL, tool.SSLCAFile = cs.SSL, cs.SSLCaFile
	if cs.SSLInsecureSet {
		tool.SSLAllowInvalidCert = cs.SSLInsecure
		tool.SSLAllowInvalidHost = cs.SSLInsecure
		tool.TLSInsecure = cs.SSLInsecure
	}
	if cs.ConnectTimeoutSet {
		tool.Timeout = seconds(cs.ConnectTimeout)
	}
	if cs.ServerSelectionTimeoutSet {
		tool.ServerSelectionTimeout = seconds(cs.ServerSelectionTimeout)
	}
	if cs.SocketTimeoutSet {
		tool.SocketTimeout = seconds(cs.SocketTimeout)
	}
	tool.ReadPreference = rp
	addr := logAddress{scheme: parts.scheme, user: user, hosts: cs.RawHosts,
		replicaSet: cs.ReplicaSet, tls: cs.SSL, readPreference: mode}
	if user != "" {
		addr.authSource = cs.AuthSource
	}
	return &Built{Tool: tool, Through: through, ReadPreference: mode,
		Address: addr.String(), masks: secretMasks(value, password)}, nil
}

// newToolOptions returns the options with every part set, as options.New makes them,
// and the defaults of the connection flags.
func newToolOptions() *options.ToolOptions {
	return &options.ToolOptions{
		AppName:   AppName,
		URI:       &options.URI{},
		General:   &options.General{},
		Verbosity: &options.Verbosity{},
		Connection: &options.Connection{Timeout: dialTimeout,
			TCPKeepAliveSeconds: tcpKeepAliveSeconds, Compressors: noCompressors},
		SSL:       &options.SSL{},
		Auth:      &options.Auth{},
		Kerberos:  &options.Kerberos{},
		Namespace: &options.Namespace{},
	}
}

// uriReadPref returns the read preference of the parsed uri as configureClient of
// mongo-tools makes it: the mode, DefaultReadPreference without one, the tags and
// maxStalenessSeconds. Neither the driver nor the read preference specification takes
// tags or maxStalenessSeconds with primary, even with the value 0 that configureClient
// leaves out.
func uriReadPref(cs *connstring.ConnString) (*readpref.ReadPref, error) {
	name := cs.ReadPreference
	if name == "" {
		name = DefaultReadPreference
	}
	mode, err := readpref.ModeFromString(name)
	if err != nil || (mode == readpref.PrimaryMode && cs.MaxStalenessSet) {
		return nil, errReadPref
	}
	var opts []readpref.Option
	if tagSets := tag.NewTagSetsFromMaps(cs.ReadPreferenceTagSets); len(tagSets) > 0 {
		opts = append(opts, readpref.WithTagSets(tagSets...))
	}
	if cs.MaxStaleness != 0 {
		opts = append(opts, readpref.WithMaxStaleness(cs.MaxStaleness))
	}
	rp, err := readpref.New(mode, opts...)
	if err != nil {
		return nil, errReadPref
	}
	return rp, nil
}

// seconds returns d in whole seconds rounded up, so that a timeout below a second does
// not turn into none.
func seconds(d time.Duration) int {
	return int((d + time.Second - 1) / time.Second)
}

// logAddress is the part of a connection that the log may show.
type logAddress struct {
	scheme         string
	user           string
	hosts          []string
	authSource     string
	replicaSet     string
	tls            bool
	readPreference string
}

// String returns scheme://[user@]hosts/ with the parameters authSource, replicaSet,
// tls=true and readPreference in this order, the empty ones left out.
func (a logAddress) String() string {
	var b strings.Builder
	b.WriteString(a.scheme + "://")
	if a.user != "" {
		b.WriteString(url.User(a.user).String() + "@")
	}
	b.WriteString(strings.Join(a.hosts, ",") + "/")
	var params []string
	for _, p := range [][2]string{{"authSource", a.authSource},
		{"replicaSet", a.replicaSet}, {"tls", tlsParam(a.tls)},
		{"readPreference", a.readPreference}} {
		if p[1] != "" {
			params = append(params, p[0]+"="+url.QueryEscape(p[1]))
		}
	}
	if len(params) > 0 {
		b.WriteString("?" + strings.Join(params, "&"))
	}
	return b.String()
}

// tlsParam returns the value of the parameter tls: true or empty for none.
func tlsParam(tls bool) string {
	if tls {
		return "true"
	}
	return ""
}
