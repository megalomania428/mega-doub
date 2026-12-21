// cspell:ignore dctx mongoconn mongodump mongoexport mongooptions timeseries

// Package mongoconn is documented in mongoconn.go.
package mongoconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mongodb/mongo-tools/common/db"
	"github.com/mongodb/mongo-tools/common/options"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	mongooptions "go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/megalomania428/mega-doub/pkg/mask"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// MinVersion is the oldest major version of the server that the sources and the
// freezer provider support.
const MinVersion = 7

// disconnectTimeout limits the wait for the disconnection after a failed Ping, which
// runs without the cancellation of the context of Open: a server that never answers or
// a handshake that never ends keeps Open no longer.
const disconnectTimeout = 5 * time.Second

// disconnectClient disconnects a client of the driver; the tests replace it.
var disconnectClient = (*mongo.Client).Disconnect

// errNoTransport is the error of Open without WithTransport.
var errNoTransport = errors.New("transport is required")

// errNoVersion is the cause of the error of a reply to buildInfo without versionArray.
var errNoVersion = errors.New("the reply has no versionArray")

// mongoScheme matches the scheme of a MongoDB URI in any case.
var mongoScheme = regexp.MustCompile(`(?i)mongodb(?:\+srv)?://`)

// uriRest matches the part of a MongoDB URI from where it starts up to the next white
// space or the end of the text.
var uriRest = regexp.MustCompile(`^[^\s\p{Z}]*`)

// contextErrors are the errors that an error of the server still matches with
// errors.Is when its cause does.
var contextErrors = []error{context.Canceled, context.DeadlineExceeded}

// WithTransport sets the transport of the target, which Open requires: its kind gives
// the default of through, and with through: tunnel every connection of the driver goes
// through its Dial.
func WithTransport(t transport.Transport) Option {
	return func(o *buildOptions) { o.target = t }
}

// WithLogger sets the logger of the record mongo server of Open; without it the record
// goes nowhere.
func WithLogger(l *slog.Logger) Option {
	return func(o *buildOptions) { o.log = l }
}

// Collection is an entry of the list of the collections of a database: the name and
// the type, collection, view or timeseries, as listCollections returns them.
type Collection struct {
	Name string `bson:"name"`
	Type string `bson:"type"`
}

// Server is an open client of the deployment of the fields for one source or one
// freezer provider. Its methods are safe for concurrent use.
type Server struct {
	built  *Built
	client *mongo.Client
	log    *slog.Logger
	// sem is held by Version while it asks the server.
	sem chan struct{}
	// got tells that version and major hold the answer of the server.
	got     bool
	version string
	major   int32
}

// Open builds the options of the fields for the transport of WithTransport, opens a
// client of the driver with them and checks it with Ping under ctx. With through:
// tunnel every connection of the driver, those to the members of a replica set
// included, goes through Dial of the transport inside transport.DeadlineConn; with
// direct the driver dials them itself. The client and Server.Tool share the dialer and
// the options, and NewSessionProvider of mongo-tools pings under ctx as well, so ctx
// lives until the last tool of Tool has connected. After a failed Ping Open waits for
// the disconnection of the client no longer than disconnectTimeout. The caller closes
// the Server with Close.
func (c Config) Open(ctx context.Context, opts ...Option) (*Server, error) {
	o := newBuildOptions(opts)
	if o.target == nil {
		return nil, errNoTransport
	}
	b, err := c.Build(ctx, o.target.Kind(), opts...)
	if err != nil {
		return nil, err
	}
	if b.Through == ThroughTunnel {
		b.Tool.GravesDialer = tunnelDialer{target: o.target}
	}
	b.Tool.GravesPingContext = ctx
	client, err := db.GravesNewClient(*b.Tool)
	if err != nil {
		return nil, newServerError(b, "connect", err)
	}
	if err := client.Ping(ctx, b.Tool.ReadPreference); err != nil {
		disconnect(ctx, client)
		return nil, newServerError(b, "connect", err)
	}
	log := o.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Server{built: b, client: client, log: log, sem: make(chan struct{}, 1)}, nil
}

// disconnect disconnects client after a failed Ping without the cancellation of ctx and
// waits for it no longer than disconnectTimeout: the driver may wait for a handshake
// that never ends, and then the disconnection goes on in the background.
func disconnect(ctx context.Context, client *mongo.Client) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), disconnectTimeout)
	done := make(chan struct{})
	disconnectFunc := disconnectClient
	go func() {
		defer close(done)
		defer cancel()
		_ = disconnectFunc(client, dctx)
	}()
	select {
	case <-done:
	case <-dctx.Done():
	}
}

// Tool returns a copy of the options of mongodump and mongoexport with the dialer and
// the Ping context of the client. The parts under pointers, such as Namespace, are
// shared with the Server and the other copies: a caller replaces a part instead of
// changing it.
func (s *Server) Tool() *options.ToolOptions {
	tool := *s.built.Tool
	return &tool
}

// Address returns the connection string for the log, without secrets.
func (s *Server) Address() string {
	return s.built.Address
}

// Through returns the effective way of the connections, tunnel or direct.
func (s *Server) Through() string {
	return s.built.Through
}

// ReadPreference returns the mode of the read preference for the InputOptions of
// mongodump.
func (s *Server) ReadPreference() string {
	return s.built.ReadPreference
}

// Masks returns the secrets of the fields, the password or the value of uri and the
// password in it, for the masks of the logger of an instance of mongo-tools.
func (s *Server) Masks() []string {
	return slices.Clone(s.built.masks)
}

// Version returns the version of the server from buildInfo, such as 8.0.4. The first
// answer writes the record mongo server with version and replica_set, the name of the
// replica set from hello, empty for a server outside one, and stays for the next calls,
// an unsupported version included. A server older than MinVersion is an error with its
// version. A failed command is neither kept nor logged: the next call asks again.
func (s *Server) Version(ctx context.Context) (string, error) {
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-s.sem }()
	if !s.got {
		var info struct {
			Version      string  `bson:"version"`
			VersionArray []int32 `bson:"versionArray"`
		}
		if err := s.command(ctx, "admin", "buildInfo", &info); err != nil {
			return "", err
		}
		if len(info.VersionArray) == 0 {
			return "", newServerError(s.built, "buildInfo", errNoVersion)
		}
		var hello struct {
			SetName string `bson:"setName"`
		}
		if err := s.command(ctx, "admin", "hello", &hello); err != nil {
			return "", err
		}
		s.log.Info("mongo server", "version", info.Version, "replica_set", hello.SetName)
		s.got, s.version, s.major = true, info.Version, info.VersionArray[0]
	}
	if s.major < MinVersion {
		return s.version, fmt.Errorf("mongo server version %s is not supported: "+
			"%d.0 or newer is required", s.version, MinVersion)
	}
	return s.version, nil
}

// Databases returns the names of the databases of the server from listDatabases with
// nameOnly, in the order of the server. It checks Version first.
func (s *Server) Databases(ctx context.Context) ([]string, error) {
	if _, err := s.Version(ctx); err != nil {
		return nil, err
	}
	var reply struct {
		Databases []struct {
			Name string `bson:"name"`
		} `bson:"databases"`
	}
	if err := s.command(ctx, "admin", "listDatabases", &reply,
		bson.E{Key: "nameOnly", Value: true}); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(reply.Databases))
	for _, d := range reply.Databases {
		names = append(names, d.Name)
	}
	return names, nil
}

// Collections returns every entry of listCollections with nameOnly of the database,
// views and system collections included, in the order of the server. It checks Version
// first and reads the whole cursor, so a failed batch is an error and never a shorter
// list.
func (s *Server) Collections(ctx context.Context, database string) ([]Collection, error) {
	if _, err := s.Version(ctx); err != nil {
		return nil, err
	}
	cursor, err := s.client.Database(database).RunCommandCursor(ctx,
		bson.D{{Key: "listCollections", Value: 1}, {Key: "nameOnly", Value: true}},
		s.runOptions())
	if err != nil {
		return nil, newServerError(s.built, "listCollections", err)
	}
	list := []Collection{}
	if err := cursor.All(ctx, &list); err != nil {
		return nil, newServerError(s.built, "listCollections", err)
	}
	return list, nil
}

// Close disconnects the client under ctx. A second call is an error.
func (s *Server) Close(ctx context.Context) error {
	if err := s.client.Disconnect(ctx); err != nil {
		return newServerError(s.built, "disconnect", err)
	}
	return nil
}

// command runs the command {name: 1} with the elements extra on the database with the
// read preference of the fields and decodes the reply into out. The methods of the
// driver for the lists would pick the primary whatever the read preference is.
func (s *Server) command(ctx context.Context, database, name string, out any,
	extra ...bson.E) error {
	cmd := append(bson.D{{Key: name, Value: 1}}, extra...)
	err := s.client.Database(database).RunCommand(ctx, cmd, s.runOptions()).Decode(out)
	if err != nil {
		return newServerError(s.built, name, err)
	}
	return nil
}

// runOptions returns the options of a command with the read preference of the fields,
// its tags and maxStalenessSeconds included.
func (s *Server) runOptions() *mongooptions.RunCmdOptionsBuilder {
	return mongooptions.RunCmd().SetReadPreference(s.built.Tool.ReadPreference)
}

// tunnelDialer opens the connections of the driver with Dial of the transport of the
// target. The driver sets a deadline before every read and write, and a channel of ssh
// refuses deadlines, so every connection goes into transport.DeadlineConn.
type tunnelDialer struct {
	target transport.Transport
}

// DialContext dials address of network through the transport.
func (d tunnelDialer) DialContext(ctx context.Context, network,
	address string) (net.Conn, error) {
	conn, err := d.target.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &transport.DeadlineConn{Conn: conn}, nil
}

// serverError is an error of an operation on the server: the operation, the address
// for the log and the way of the connection before the text of the cause, in which hide
// hides the secrets of the fields and the MongoDB URIs. The cause is not kept, only the
// errors of contextErrors that it matches.
type serverError struct {
	text  string
	kinds []error
}

// newServerError returns err of the operation op on the server of b as a serverError.
func newServerError(b *Built, op string, err error) error {
	text := hide(err.Error(), b.masks)
	e := &serverError{text: fmt.Sprintf("mongo %s %s through %s: %s", op, b.Address,
		b.Through, text)}
	for _, kind := range contextErrors {
		if errors.Is(err, kind) {
			e.kinds = append(e.kinds, kind)
		}
	}
	return e
}

// hide replaces the non-empty masks and every MongoDB URI in text with ***. Both are
// found in text as it is, so a secret never breaks the scheme of a URI; a URI ends at
// the first white space outside the secrets, so a secret with white space inside a URI
// leaves no part of it.
func hide(text string, masks []string) string {
	hidden := slices.Clone(masks)
	for _, loc := range mongoScheme.FindAllStringIndex(text, -1) {
		hidden = append(hidden, text[loc[0]:uriEnd(text, loc[1], masks)])
	}
	return mask.Apply(text, hidden)
}

// uriEnd returns the end of the MongoDB URI in text whose scheme ends at from: the URI
// runs up to a white space and goes on over every occurrence of a non-empty mask that
// starts no later than that white space and ends after it.
func uriEnd(text string, from int, masks []string) int {
	end := from
	for {
		end += len(uriRest.FindString(text[end:]))
		next := end
		for _, m := range masks {
			if m == "" {
				continue
			}
			for i := max(0, end-len(m)+1); i <= end; i++ {
				if strings.HasPrefix(text[i:], m) {
					next = max(next, i+len(m))
				}
			}
		}
		if next == end {
			return end
		}
		end = next
	}
}

func (e *serverError) Error() string {
	return e.text
}

// Is reports whether the cause matched target, one of contextErrors.
func (e *serverError) Is(target error) bool {
	return slices.Contains(e.kinds, target)
}

// secretMasks returns the non-empty values.
func secretMasks(values ...string) []string {
	return slices.DeleteFunc(values, func(v string) bool { return v == "" })
}
