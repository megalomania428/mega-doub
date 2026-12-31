// cspell:ignore dbconn

// Package dbconn is documented in dbconn.go.
package dbconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/megalomania428/mega-doub/pkg/lines"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// Errors of Open.
var (
	errNoTransport      = errors.New("transport is required")
	errNoLocalTransport = errors.New("local transport is required for run_on: local")
)

// Option sets a parameter of Open.
type Option func(*options)

// options are the parameters of Open.
type options struct {
	target     transport.Transport
	local      transport.Transport
	logger     *slog.Logger
	tunnel     bool
	network    string
	address    string
	tunnelOpts []transport.TunnelOption
}

// WithTransport sets the transport of the target, which Open needs. The programs run on
// it without WithTunnel, and the tunnel dials the server through it.
func WithTransport(tr transport.Transport) Option {
	return func(o *options) { o.target = tr }
}

// WithLocalTransport sets the transport of the host of mega-doub, on which the programs
// run with WithTunnel. Open needs it with WithTunnel.
func WithLocalTransport(tr transport.Transport) Option {
	return func(o *options) { o.local = tr }
}

// WithLogger sets the logger of the place and of its tunnel; nil or no option discards
// the records.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// WithTunnel is run_on: local: the programs run on the local transport and reach the
// server at address of network on the side of the target through a tunnel with opts.
func WithTunnel(network, address string, opts ...transport.TunnelOption) Option {
	return func(o *options) {
		o.tunnel, o.network, o.address, o.tunnelOpts = true, network, address, opts
	}
}

// Place is where a source runs its programs. The transports belong to the caller: Close
// does not close them.
type Place struct {
	run    transport.Transport
	log    *slog.Logger
	tunnel *transport.Tunnel
}

// Open opens the place and skips nil options. The cancellation of ctx closes the tunnel
// of WithTunnel, so ctx must last as long as the place.
func Open(ctx context.Context, opts ...Option) (*Place, error) {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.target == nil {
		return nil, errNoTransport
	}
	log := o.logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	p := &Place{run: o.target, log: log}
	if o.tunnel {
		if o.local == nil {
			return nil, errNoLocalTransport
		}
		tunnelOpts := append(slices.Clip(o.tunnelOpts), transport.WithTunnelLogger(log))
		tunnel, err := transport.OpenTunnel(ctx, o.target, o.network, o.address,
			tunnelOpts...)
		if err != nil {
			return nil, fmt.Errorf("open tunnel: %w", err)
		}
		p.run, p.tunnel = o.local, tunnel
	}
	return p, nil
}

// Transport returns the transport that runs the programs of the place.
func (p *Place) Transport() transport.Transport {
	return p.run
}

// Logger returns the logger of the place, never nil.
func (p *Place) Logger() *slog.Logger {
	return p.log
}

// Tunnel returns the tunnel of WithTunnel, nil without it.
func (p *Place) Tunnel() *transport.Tunnel {
	return p.tunnel
}

// Close closes the tunnel and returns its error; a repeated call returns the same
// result. Without a tunnel, also on a nil place, it does nothing.
func (p *Place) Close() error {
	if p == nil || p.tunnel == nil {
		return nil
	}
	return p.tunnel.Close()
}

// Record names the records of Lines: the message and the field program.
type Record struct {
	Msg     string
	Program string
}

// Lines runs cmd on the transport of the place and returns the lines of its stdout with
// the error of the run as it is. Lines of stdout go to the record at the level debug,
// lines of stderr at the level info.
func (p *Place) Lines(ctx context.Context, cmd transport.Cmd,
	rec Record) ([]string, error) {
	var out []string
	debug := Output(p.log, slog.LevelDebug, rec.Msg, rec.Program, "stdout")
	stdout := lines.NewWriter(func(line string) {
		out = append(out, line)
		debug(line)
	})
	stderr := lines.NewWriter(
		Output(p.log, slog.LevelInfo, rec.Msg, rec.Program, "stderr"))
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := p.run.Run(ctx, cmd)
	stdout.Flush()
	stderr.Flush()
	return out, err
}
