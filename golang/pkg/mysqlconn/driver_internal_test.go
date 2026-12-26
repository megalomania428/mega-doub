// cspell:ignore mysqlconn

package mysqlconn

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

// pipeTransport is the local transport whose Dial records its arguments and returns conn
// or err.
type pipeTransport struct {
	transport.Transport
	conn  net.Conn
	err   error
	dials [][2]string
}

// Dial records network and address and returns the connection or the error.
func (p *pipeTransport) Dial(_ context.Context, network,
	address string) (net.Conn, error) {
	p.dials = append(p.dials, [2]string{network, address})
	if p.err != nil {
		return nil, p.err
	}
	return p.conn, nil
}

func Test_targetDialer(t *testing.T) {
	errDial := errors.New("dial refused")
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})
	tests := []struct {
		name    string
		target  *pipeTransport
		wantErr error
	}{
		{
			name:   "wraps the connection",
			target: &pipeTransport{Transport: transport.NewLocal(), conn: client},
		},
		{
			name:    "returns the error of Dial",
			target:  &pipeTransport{Transport: transport.NewLocal(), err: errDial},
			wantErr: errDial,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn, err := targetDialer(tt.target)(context.Background(), "unix", DefaultHost)
			if want := [][2]string{{"unix", DefaultHost}}; !slices.Equal(tt.target.dials,
				want) {
				t.Errorf("Dial calls = %v, want %v", tt.target.dials, want)
			}
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) || conn != nil {
					t.Errorf("targetDialer() = %v, %v, want nil, %v", conn, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("targetDialer() error = %v", err)
			}
			dc, ok := conn.(*transport.DeadlineConn)
			if !ok || dc.Conn != client {
				t.Errorf("targetDialer() connection = %T, want *transport.DeadlineConn "+
					"over the connection of Dial", conn)
			}
		})
	}
}

func Test_driverLogger_Print(t *testing.T) {
	errJoined := errors.Join(errors.New("first"), errors.New("second"))
	tests := []struct {
		name string
		v    []any
		want []string
	}{
		{
			name: "one line",
			v:    []any{"packets.go:60 ", "unexpected EOF"},
			want: []string{"packets.go:60 unexpected EOF"},
		},
		{
			name: "line feed at the end",
			v:    []any{"closing bad idle connection: EOF\n"},
			want: []string{"closing bad idle connection: EOF"},
		},
		{
			name: "error of two lines",
			v:    []any{"packets.go:60 ", errJoined},
			want: []string{"packets.go:60 first", "second"},
		},
		{
			name: "carriage returns and an empty line",
			v:    []any{"first\r\n\r\nsecond\r\n"},
			want: []string{"first", "second"},
		},
		{
			name: "empty",
			v:    []any{""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			driverLogger(func(line string) { got = append(got, line) }).Print(tt.v...)
			if !slices.Equal(got, tt.want) {
				t.Errorf("driverLogger.Print(%q) lines = %q, want %q", tt.v, got, tt.want)
			}
		})
	}
}
