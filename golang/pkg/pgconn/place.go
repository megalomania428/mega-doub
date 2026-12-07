// cspell:ignore pgconn PGHOST PGPORT pgx psql

// Package pgconn is documented in pgconn.go.
package pgconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Errors of Open and PgxConfig.
var (
	errNoTransport      = errors.New("transport is required")
	errNoLocalTransport = errors.New("local transport is required for run_on: local")
)

// WithTransport sets the transport of the target. Open runs the programs on it with
// run_on: target and dials the server through it with run_on: local; the client pgx and
// PgxConfig always dial through it. Open and PgxConfig need it.
func WithTransport(tr transport.Transport) Option {
	return func(o *options) { o.target = tr }
}

// WithLocalTransport sets the transport of the host of mega-doub, on which Open runs the
// programs with run_on: local. Open needs it with run_on: local.
func WithLocalTransport(tr transport.Transport) Option {
	return func(o *options) { o.local = tr }
}

// WithLogger sets the logger of the records of the place, of its client and of its
// tunnel; nil or no option discards them.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// Place is where a source runs its PostgreSQL programs, chosen by run_on, with the
// client of the source. With run_on: local it holds the tunnel to the server on the side
// of the target. The transports belong to the caller: Close does not close them.
type Place struct {
	cfg     Config
	run     transport.Transport
	secrets secret.Resolver
	log     *slog.Logger
	tunnel  *transport.Tunnel
	port    int
	client  Client
}

// Open opens the place of the fields. With run_on: target the programs run on the
// transport of WithTransport. With run_on: local they run on the transport of
// WithLocalTransport, and a tunnel through the target leads to the server: to the unix
// socket <host>/.s.PGSQL.<port> when host starts with /, otherwise to <host>:<port> over
// tcp. Its local socket .s.PGSQL.<port> lies in a new directory of the system temporary
// directory. The cancellation of ctx closes the tunnel, so ctx must last as long as the
// place. WithSecrets sets the resolver of password and WithLogger the logger.
func (c Config) Open(ctx context.Context, opts ...Option) (*Place, error) {
	o := newOptions(opts)
	if o.target == nil {
		return nil, errNoTransport
	}
	log := o.logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	e := c.Effective()
	p := &Place{cfg: c, run: o.target, secrets: o.secrets, log: log, port: *e.Port}
	if *e.RunOn == RunOnLocal {
		if o.local == nil {
			return nil, errNoLocalTransport
		}
		network, address := serverAddress(*e.Host, *e.Port)
		tunnel, err := transport.OpenTunnel(ctx, o.target, network, address,
			transport.WithSocketName(socketName(*e.Port)),
			transport.WithTunnelLogger(log))
		if err != nil {
			return nil, fmt.Errorf("open tunnel: %w", err)
		}
		p.run, p.tunnel = o.local, tunnel
	}
	p.client = newVersionClient(&psqlClient{place: p}, log)
	if *e.Client == ClientPgx {
		p.client = newVersionClient(
			&pgxClient{cfg: c, target: o.target, secrets: o.secrets}, log)
	}
	return p, nil
}

// Command returns the command of the program as Config.Command does, with the resolver
// of the place; with run_on: local host and port are those of the tunnel: PGHOST is the
// directory of its socket and PGPORT is the port of the fields.
func (p *Place) Command(ctx context.Context, program string,
	opts ...Option) (transport.Cmd, error) {
	all := append([]Option{WithSecrets(p.secrets)}, opts...)
	if p.tunnel != nil {
		all = append(all, WithAddress(p.tunnel.Dir(), p.port))
	}
	return p.cfg.Command(ctx, program, all...)
}

// Transport returns the transport that runs the programs of the place.
func (p *Place) Transport() transport.Transport {
	return p.run
}

// Client returns the client of the place, the same one on every call.
func (p *Place) Client() Client {
	return p.client
}

// Close closes the tunnel of run_on: local and returns its error; a repeated call
// returns the same result. Without a tunnel it does nothing.
func (p *Place) Close() error {
	if p.tunnel == nil {
		return nil
	}
	return p.tunnel.Close()
}

// serverAddress returns the network and the address of the server on the side of the
// target: the unix socket in the directory host, or host and port over tcp.
func serverAddress(host string, port int) (string, string) {
	if strings.HasPrefix(host, "/") {
		return "unix", path.Join(host, socketName(port))
	}
	return "tcp", net.JoinHostPort(host, strconv.Itoa(port))
}

// socketName returns the file name of the socket of the server on port.
func socketName(port int) string {
	return ".s.PGSQL." + strconv.Itoa(port)
}
