// cspell:ignore dbconn mariadb mysqlconn

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/pkg/dbconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// errNoFamily is the error of Open without WithFamily.
var errNoFamily = errors.New("family is required")

// WithTransport sets the transport of the target, which Open needs: the programs run on
// it with run_on: target, with run_on: local the tunnel dials the server through it, and
// the client driver dials the server through it with any run_on.
func WithTransport(tr transport.Transport) Option {
	return func(o *options) { o.target = tr }
}

// WithLocalTransport sets the transport of the host of mega-doub: with run_on: local
// Open needs it and runs the programs on it.
func WithLocalTransport(tr transport.Transport) Option {
	return func(o *options) { o.local = tr }
}

// WithLogger sets the logger of the place, of its client and of its tunnel; nil or no
// option discards the records.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// WithFamily sets the family of the server and of the programs, which Open needs: the
// type of the source knows it.
func WithFamily(f Family) Option {
	return func(o *options) { o.family = f }
}

// Place is where a source runs its programs, chosen by run_on, with the client of the
// source. The transports belong to the caller: Close does not close them.
type Place struct {
	*dbconn.Place
	cfg     Config
	secrets secret.Resolver
	family  Family
	host    string // host of the address of the tunnel, "" without a tunnel
	port    int    // port of the address of the tunnel
	client  Client
	target  transport.Transport // transport of the target, which the driver dials through
}

// Open opens the place of the fields. With run_on: local a tunnel through the target
// leads from a unix socket to the socket host, when it starts with /, or from a port of
// 127.0.0.1 to host:port; ctx ends it.
func (c Config) Open(ctx context.Context, opts ...Option) (*Place, error) {
	o := newOptions(opts)
	switch o.family {
	case FamilyMySQL, FamilyMariaDB:
	case "":
		return nil, errNoFamily
	default:
		return nil, fmt.Errorf("unknown family %q", o.family)
	}
	e := c.Effective()
	var tunnel dbconn.Option
	if *e.RunOn == RunOnLocal {
		network, address := serverAddress(*e.Host, *e.Port)
		var tunnelOpts []transport.TunnelOption
		if network == "tcp" {
			// The clients of MySQL take a socket for a secure channel and send the
			// password of caching_sha2_password in clear text, which the server refuses
			// over tcp without TLS: the listener keeps the kind of the channel.
			tunnelOpts = append(tunnelOpts, transport.WithTCPListener())
		}
		tunnel = dbconn.WithTunnel(network, address, tunnelOpts...)
	}
	base, err := dbconn.Open(ctx, tunnel, dbconn.WithLogger(o.logger),
		dbconn.WithTransport(o.target), dbconn.WithLocalTransport(o.local))
	if err != nil {
		return nil, err
	}
	p := &Place{Place: base, cfg: c, secrets: o.secrets, family: o.family,
		target: o.target}
	if err := p.tunnelAddress(*e.Port); err != nil {
		_ = base.Close()
		return nil, err
	}
	if *e.Client == ClientDriver {
		p.client = newDriverClient(p, o.target)
	} else {
		p.client = newProgramClient(p)
	}
	return p, nil
}

// tunnelAddress keeps the address of the tunnel for the programs: its socket with port
// of the fields, or host and port of its tcp listener.
func (p *Place) tunnelAddress(port int) error {
	t := p.Tunnel()
	switch {
	case t == nil:
		return nil
	case t.Network() != "tcp":
		p.host, p.port = t.Addr(), port
		return nil
	}
	host, value, err := net.SplitHostPort(t.Addr())
	if err != nil {
		return fmt.Errorf("address of the tunnel: %w", err)
	}
	p.port, err = strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("address of the tunnel: %w", err)
	}
	p.host = host
	return nil
}

// Command returns the command of the program as Config.Command does, with the resolver
// of the place; with run_on: local the address is that of the tunnel.
func (p *Place) Command(ctx context.Context, program string,
	opts ...Option) (transport.Cmd, error) {
	extra := []Option{WithSecrets(p.secrets)}
	if p.host != "" {
		extra = append(extra, WithAddress(p.host, p.port))
	}
	return p.cfg.Command(ctx, program, slices.Concat(opts, extra)...)
}

// Family returns the family of WithFamily.
func (p *Place) Family() Family {
	return p.family
}

// Client returns the client of the place, the same one on every call.
func (p *Place) Client() Client {
	return p.client
}

// familyOptions returns the options of the programs of the family of the place.
func (p *Place) familyOptions() []Option {
	if p.family == FamilyMySQL {
		return []Option{WithoutLoginPaths()}
	}
	return nil
}

// newOptions applies opts, skipping nil ones.
func newOptions(opts []Option) options {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// serverAddress returns the network and the address of the server on the side of the
// target: the unix socket host, or host and port over tcp.
func serverAddress(host string, port int) (string, string) {
	if strings.HasPrefix(host, "/") {
		return "unix", host
	}
	return "tcp", net.JoinHostPort(host, strconv.Itoa(port))
}
