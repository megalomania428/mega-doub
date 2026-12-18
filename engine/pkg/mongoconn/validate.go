// cspell:ignore mongoconn connstring TLSCA DBSRV throughs

// Package mongoconn is documented in mongoconn.go.
package mongoconn

import (
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Allowed values of through and read_preference in the order of the messages.
var (
	throughs        = []string{ThroughTunnel, ThroughDirect}
	readPreferences = []string{"primary", "primaryPreferred", "secondary",
		"secondaryPreferred", "nearest"}
)

// Messages of the problems; Build returns those of uri as errors too.
const (
	msgEmpty      = "must not be empty"
	msgWithURI    = "is not allowed with uri"
	msgAddress    = "must be host:port with a port from 1 to 65535"
	msgAbsolute   = "must be an absolute path"
	msgScheme     = "must start with mongodb:// or mongodb+srv://"
	msgNoHost     = "must have a host"
	msgInvalidURI = "is not a valid MongoDB connection string"
	msgNoPassword = "has a user without password"
	msgSRVTunnel  = "mongodb+srv is not supported through tunnel"
	msgSRVLookup  = "mongodb+srv lookup failed"
	msgGSSAPI     = "authMechanism GSSAPI is not supported"
	msgLocal      = "tunnel works as direct with transport local"
)

// userInfoMechanisms are the authentication mechanisms whose credentials configureClient
// of mongo-tools takes from the parsed connection string only.
var userInfoMechanisms = []string{"MONGODB-AWS", "MONGODB-OIDC"}

// noPasswordMechanisms are the authentication mechanisms that need no password, as
// ShouldAskForPassword of mongo-tools has them, and MONGODB-AWS, which may take the
// credentials from the environment.
var noPasswordMechanisms = []string{"MONGODB-X509", "GSSAPI", "MONGODB-OIDC",
	"MONGODB-AWS"}

// Validate checks the fields in the order of the schema, one problem per path. The paths
// are the keys of the fields and the messages leave out the values. With uri every other
// set field but through is a problem and only a plain uri is checked: a reference is
// read by Build. config.Validate checks the syntax of uri and password with every secret
// reference.
func (c Config) Validate() []config.Problem {
	var found []config.Problem
	report := func(path, msg string) {
		found = append(found, config.Problem{Path: path, Message: msg})
	}
	withURI := c.URI != ""
	// excluded reports a field that is set with uri and tells whether it is.
	excluded := func(path string, set bool) bool {
		if withURI && set {
			report(path, msgWithURI)
			return true
		}
		return false
	}
	if !excluded("hosts", c.Hosts != nil) && c.Hosts != nil {
		if len(c.Hosts) == 0 {
			report("hosts", msgEmpty)
		}
		for i, host := range c.Hosts {
			if !validAddress(host) {
				report("hosts["+strconv.Itoa(i)+"]", msgAddress)
			}
		}
	}
	if withURI {
		if msg := literalProblem(c.URI, c.Through); msg != "" {
			report("uri", msg)
		}
	}
	if !excluded("replica_set", c.ReplicaSet != nil) && c.ReplicaSet != nil &&
		*c.ReplicaSet == "" {
		report("replica_set", msgEmpty)
	}
	if c.Through != nil && !slices.Contains(throughs, *c.Through) {
		report("through", oneOf(throughs))
	}
	switch {
	case excluded("user", c.User != nil) || c.User == nil:
	case *c.User == "":
		report("user", msgEmpty)
	case c.Password == "":
		report("user", "requires password")
	}
	if !excluded("password", c.Password != "") && c.Password != "" && c.User == nil {
		report("password", "requires user")
	}
	if !excluded("auth_db", c.AuthDB != nil) && c.AuthDB != nil && *c.AuthDB == "" {
		report("auth_db", msgEmpty)
	}
	excluded("tls", c.TLS != nil)
	switch {
	case excluded("tls_ca", c.TLSCA != nil) || c.TLSCA == nil:
	case !filepath.IsAbs(*c.TLSCA):
		report("tls_ca", msgAbsolute)
	case c.TLS == nil || !*c.TLS:
		report("tls_ca", "requires tls: true")
	}
	if !excluded("read_preference", c.ReadPreference != nil) && c.ReadPreference != nil &&
		!slices.Contains(readPreferences, *c.ReadPreference) {
		report("read_preference", oneOf(readPreferences))
	}
	return found
}

// TargetWarnings reports through: tunnel with the transport local of the target, where
// the connections go as with direct. config.Validate shows it as a configuration warning.
func (c Config) TargetWarnings(target *config.TargetSettings) []config.Problem {
	if c.Through != nil && *c.Through == ThroughTunnel && target != nil &&
		target.Transport == transport.KindLocal {
		return []config.Problem{{Path: "through", Message: msgLocal}}
	}
	return nil
}

// validAddress tells whether address is host:port with a port from 1 to 65535 and a
// host of letters, digits, dots, hyphens and underscores, or an IPv6 address, which only
// is in brackets, so that no user info, scheme, path or parameter gets into the
// connection string.
func validAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return false
	}
	if strings.HasPrefix(address, "[") {
		if ip := net.ParseIP(host); ip == nil || !strings.Contains(host, ":") {
			return false
		}
	} else if strings.IndexFunc(host, notHostRune) >= 0 {
		return false
	}
	if strings.IndexFunc(port, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// notHostRune tells whether r is out of the letters, digits, dots, hyphens and
// underscores of a host name.
func notHostRune(r rune) bool {
	return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') &&
		r != '.' && r != '-' && r != '_'
}

// literalProblem returns the message of the problem of a plain uri and an empty one for
// a valid uri, for a reference, which Validate cannot read, and for a broken reference,
// which config.Validate reports. A mongodb+srv uri is not parsed, as the driver would
// look up its DNS records, but its mechanism is checked.
func literalProblem(ref secret.Ref, through *string) string {
	parsed, err := secret.Parse(ref)
	if err != nil || parsed.Kind != secret.KindPlain {
		return ""
	}
	parts, ok := splitURI(parsed.Body)
	switch {
	case !ok:
		return msgScheme
	case parts.hidesSecrets():
		return msgInvalidURI
	case parts.scheme == connstring.SchemeMongoDBSRV && parts.hosts() == "":
		return msgNoHost
	case parts.scheme == connstring.SchemeMongoDBSRV:
		if through != nil && *through == ThroughTunnel {
			return msgSRVTunnel
		}
		return parts.mechanismProblem()
	}
	_, msg := parseURI(parsed.Body, parts)
	return msg
}

// parseURI parses value split into parts and returns the connection string or the
// message of its problem. It rejects the forms that SanitizeURI of mongo-tools does not
// hide and the mechanism before the driver, which looks up DNS records for mongodb+srv,
// and the user without password before the validation of the driver, whose errors
// would hide it.
func parseURI(value string, parts uriParts) (*connstring.ConnString, string) {
	if parts.hidesSecrets() {
		return nil, msgInvalidURI
	}
	if msg := parts.mechanismProblem(); msg != "" {
		return nil, msg
	}
	cs, err := connstring.Parse(value)
	if err != nil {
		var dnsErr *net.DNSError
		if parts.scheme == connstring.SchemeMongoDBSRV && errors.As(err, &dnsErr) {
			return nil, msgSRVLookup
		}
		return nil, msgInvalidURI
	}
	if needsPassword(cs) {
		return nil, msgNoPassword
	}
	if err := cs.Validate(); err != nil {
		return nil, msgInvalidURI
	}
	return cs, ""
}

// hidesSecrets tells whether the connection string has a form that SanitizeURI of
// mongo-tools, which cleans the errors of its connection, does not hide: a ? in the
// user info, where the user info ends at the first @ as the driver has it, a # in the
// rest, which ends the value of a secret parameter for SanitizeURI but not for the
// driver, or a name of a parameter that is not ASCII letters, digits and underscores.
// The driver decodes the names and lowers their case, so a name with a percent sign or
// with a letter such as U+0130 becomes a secret one that the regular expressions of
// SanitizeURI do not recognize, while the names of those only have ASCII characters.
func (p uriParts) hidesSecrets() bool {
	if strings.Contains(p.userInfo, "?") || strings.Contains(p.rest, "#") {
		return true
	}
	for _, pair := range p.queryPairs() {
		key, _, _ := strings.Cut(pair, "=")
		if key == "" || strings.IndexFunc(key, notNameRune) >= 0 {
			return true
		}
	}
	return false
}

// notNameRune tells whether r is out of the ASCII letters, digits and underscores.
func notNameRune(r rune) bool {
	return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') &&
		r != '_'
}

// queryPairs returns the pairs of the query, split at & and ; as the driver splits it.
func (p uriParts) queryPairs() []string {
	_, query, found := strings.Cut(p.rest, "?")
	if !found {
		return nil
	}
	return strings.FieldsFunc(query, func(r rune) bool { return r == '&' || r == ';' })
}

// mechanismProblem returns the message of the problem of authMechanism, read from the
// query as the driver reads it: the name in any case, the last value, decoded. Only
// an upper case mechanism is valid and GSSAPI is not supported.
func (p uriParts) mechanismProblem() string {
	mechanism := ""
	for _, pair := range p.queryPairs() {
		key, value, _ := strings.Cut(pair, "=")
		if !strings.EqualFold(key, "authMechanism") {
			continue
		}
		var err error
		if mechanism, err = url.QueryUnescape(value); err != nil {
			return msgInvalidURI
		}
	}
	switch {
	case mechanism != strings.ToUpper(mechanism):
		return msgInvalidURI
	case mechanism == "GSSAPI":
		return msgGSSAPI
	}
	return ""
}

// needsPassword tells whether the connection string has a user without a password for
// a mechanism that needs one.
func needsPassword(cs *connstring.ConnString) bool {
	return cs.Username != "" && cs.Password == "" &&
		!slices.Contains(noPasswordMechanisms, strings.ToUpper(cs.AuthMechanism))
}

// uriParts is a connection string split as the driver splits it: the scheme, the user
// info, which ends at the first @, and the rest after them.
type uriParts struct {
	scheme   string
	userInfo string
	rest     string
}

// splitURI splits value and tells whether it starts with a scheme of MongoDB.
func splitURI(value string) (uriParts, bool) {
	var p uriParts
	switch {
	case strings.HasPrefix(value, connstring.SchemeMongoDBSRV+"://"):
		p.scheme = connstring.SchemeMongoDBSRV
	case strings.HasPrefix(value, connstring.SchemeMongoDB+"://"):
		p.scheme = connstring.SchemeMongoDB
	default:
		return p, false
	}
	p.rest = value[len(p.scheme)+len("://"):]
	if userInfo, rest, found := strings.Cut(p.rest, "@"); found {
		p.userInfo, p.rest = userInfo, rest
	}
	return p, true
}

// hosts returns the host list of the parts, the rest up to / or ?.
func (p uriParts) hosts() string {
	if i := strings.IndexAny(p.rest, "/?"); i >= 0 {
		return p.rest[:i]
	}
	return p.rest
}

// oneOf returns the message for a value out of values.
func oneOf(values []string) string {
	return "must be one of " + strings.Join(values, ", ")
}
