// cspell:ignore dbsource

package dbsource_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/dbsource"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// testPlace is the place of the tests: it counts its closes and returns err from them.
type testPlace struct {
	closes int
	err    error
}

// Close counts the close and returns the error of the place.
func (p *testPlace) Close() error {
	p.closes++
	return p.err
}

// testConn are the connection fields of the tests; Effective sets the default port.
type testConn struct {
	Host string `yaml:"host,omitempty"`
	Port int    `yaml:"port,omitempty"`
}

// Effective returns the fields with the port 3306 when it is not set.
func (c testConn) Effective() testConn {
	if c.Port == 0 {
		c.Port = 3306
	}
	return c
}

func TestOpen(t *testing.T) {
	errNoTransport := errors.New("no transport")
	errOpen := errors.New("open")
	errStep := errors.New("step")
	errClose := errors.New("close")
	runtime := func() *source.Runtime {
		return &source.Runtime{Log: slog.New(slog.DiscardHandler),
			Transport: transport.NewLocal()}
	}
	type args struct {
		rt       *source.Runtime
		openErr  error
		closeErr error
		steps    []error
	}
	tests := []struct {
		name       string
		args       args
		wantErr    string
		wantOpened bool
		wantSteps  int
		wantCloses int
	}{
		{name: "no runtime", args: args{}, wantErr: "no transport"},
		{name: "no transport", args: args{rt: &source.Runtime{}}, wantErr: "no transport"},
		{name: "failed open", args: args{rt: runtime(), openErr: errOpen},
			wantErr: "open", wantOpened: true},
		{name: "steps in order", args: args{rt: runtime(), steps: []error{nil, nil}},
			wantOpened: true, wantSteps: 2},
		{name: "failed step closes the place", args: args{rt: runtime(),
			steps: []error{nil, errStep, nil}}, wantErr: "step", wantOpened: true,
			wantSteps: 2, wantCloses: 1},
		{name: "failed step and failed close", args: args{rt: runtime(),
			steps: []error{errStep}, closeErr: errClose},
			wantErr: "step\nclose tunnel: close", wantOpened: true, wantSteps: 1,
			wantCloses: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			place := &testPlace{err: tt.args.closeErr}
			opened := false
			open := func(_ context.Context, rt *source.Runtime,
				log *slog.Logger) (*testPlace, error) {
				opened = true
				if rt != tt.args.rt || log != rt.Logger() {
					t.Errorf("open() got another runtime or logger")
				}
				if tt.args.openErr != nil {
					return nil, tt.args.openErr
				}
				return place, nil
			}
			var order []int
			steps := make([]dbsource.Step[*testPlace], len(tt.args.steps))
			for i, stepErr := range tt.args.steps {
				steps[i] = func(_ context.Context, p *testPlace) error {
					if p != place {
						t.Errorf("step %d got another place", i)
					}
					order = append(order, i)
					return stepErr
				}
			}
			got, log, err := dbsource.Open(context.Background(), tt.args.rt,
				errNoTransport, open, steps...)
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if gotErr != tt.wantErr {
				t.Fatalf("Open() error = %q, want %q", gotErr, tt.wantErr)
			}
			if opened != tt.wantOpened {
				t.Errorf("open called = %v, want %v", opened, tt.wantOpened)
			}
			wantOrder := []int{}
			for i := range tt.wantSteps {
				wantOrder = append(wantOrder, i)
			}
			if !reflect.DeepEqual(append([]int{}, order...), wantOrder) {
				t.Errorf("steps run = %v, want %v", order, wantOrder)
			}
			if place.closes != tt.wantCloses {
				t.Errorf("closes = %d, want %d", place.closes, tt.wantCloses)
			}
			if err != nil {
				if got != nil || log != nil {
					t.Errorf("Open() = %v, %v with an error, want nil", got, log)
				}
				return
			}
			if got != place || log != tt.args.rt.Logger() {
				t.Errorf("Open() = %v, %v, want the place and the logger of rt", got, log)
			}
		})
	}
}

func TestClose(t *testing.T) {
	place := &testPlace{err: errors.New("close")}
	report := &source.Report{}
	var err error
	dbsource.Close(place, &report, &err)
	if err != nil || place.closes != 1 ||
		!reflect.DeepEqual(report.Warnings, []string{"close tunnel: close"}) {
		t.Errorf("Close() = %v, closes %d, warnings %q, want the warning", err,
			place.closes, report.Warnings)
	}
}

func TestShow(t *testing.T) {
	b := config.SourceBase{Type: "test", ID: "db"}
	tests := []struct {
		name string
		conn testConn
		want dbsource.Base[testConn]
	}{
		{name: "default", conn: testConn{Host: "h"},
			want: dbsource.Base[testConn]{SourceBase: b, Config: testConn{Host: "h",
				Port: 3306}}},
		{name: "set", conn: testConn{Port: 3307},
			want: dbsource.Base[testConn]{SourceBase: b, Config: testConn{Port: 3307}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dbsource.Show(b, tt.conn); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Show() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestBase_inline(t *testing.T) {
	out, err := yaml.Dump(dbsource.Show(config.SourceBase{Type: "test", ID: "db"},
		testConn{Host: "h"}))
	if err != nil {
		t.Fatalf("yaml.Dump() error = %v", err)
	}
	// The keys of the connection fields follow those of the base, without a key Config.
	lines := strings.Split(string(out), "\n")
	last := -1
	for _, line := range []string{"type: test", "id: db", "host: h", "port: 3306"} {
		i := slices.Index(lines, line)
		if i <= last {
			t.Fatalf("YAML %q has no line %q after the previous one", out, line)
		}
		last = i
	}
	if strings.Contains(strings.ToLower(string(out)), "config") {
		t.Errorf("YAML %q has the key of the field Config", out)
	}
}
