// cspell:ignore pgconn pgsource

package pgsource_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/pgconn"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/source/pgsource"
)

// testType is the source type that the tests register.
const testType = "pgsource_test"

// testConfig is the configuration of the test type.
type testConfig struct {
	config.SourceBase `yaml:",inline"`
	pgconn.Config     `yaml:",inline"`
	Name              string `yaml:"name"`
}

func (testConfig) Validate() []config.Problem { return nil }

// otherConfig is a configuration of the test type that is not testConfig.
type otherConfig struct {
	config.SourceBase `yaml:",inline"`
}

func (otherConfig) Validate() []config.Problem { return nil }

// testSource is the source of testConfig.
type testSource struct {
	id string
}

func (s *testSource) ID() string { return s.id }

func (s *testSource) Run(
	context.Context, *source.Runtime, string,
) (*source.Report, error) {
	return &source.Report{}, nil
}

func newTestSource(c testConfig) *testSource {
	return &testSource{id: c.ID}
}

func ptr[T any](v T) *T {
	return &v
}

func TestOpen(t *testing.T) {
	errNoTransport := errors.New("test: the runtime has no transport")
	tests := []struct {
		name string
		rt   *source.Runtime
	}{
		{name: "no runtime"},
		{name: "no transport", rt: &source.Runtime{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			place, log, err := pgsource.Open(context.Background(), pgconn.Config{}, tt.rt,
				errNoTransport, pgsource.WithVersion(), pgsource.WithClientCheck("pg_dump"))
			if place != nil || log != nil || !errors.Is(err, errNoTransport) {
				t.Errorf("Open() = %v, %v, %v, want nil, nil, %v", place, log, err,
					errNoTransport)
			}
		})
	}
}

func TestShow(t *testing.T) {
	b := config.SourceBase{Type: testType, ID: "pg"}
	got := pgsource.Show(b, pgconn.Config{Port: ptr(5433)})
	want := pgsource.Base{SourceBase: b, Config: pgconn.Config{
		Host: ptr(pgconn.DefaultHost), Port: ptr(5433), RunOn: ptr(pgconn.RunOnTarget),
		Client: ptr(pgconn.ClientPsql)}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Show() = %+v, want %+v", got, want)
	}
	out, err := yaml.Dump(struct {
		pgsource.Base `yaml:",inline"`
		Args          []string `yaml:"args"`
	}{Base: got, Args: []string{}})
	if err != nil {
		t.Fatalf("yaml.Dump() error = %v", err)
	}
	// The keys keep the order of Base and then of the own fields of the outer type.
	lines := strings.Split(string(out), "\n")
	last := -1
	for _, line := range []string{"type: pgsource_test", "id: pg",
		"host: " + pgconn.DefaultHost, "port: 5433", "run_on: target", "client: psql",
		"args: []"} {
		i := slices.Index(lines, line)
		if i <= last {
			t.Fatalf("YAML %q has no line %q after the previous one", out, line)
		}
		last = i
	}
}

var registerOnce sync.Once

func TestRegister(t *testing.T) {
	pgsource.Register(&registerOnce, testType, newTestSource)
	pgsource.Register(&registerOnce, testType, newTestSource)
	got, err := source.Build(testConfig{SourceBase: config.SourceBase{Type: testType,
		ID: "pg"}})
	if err != nil {
		t.Fatalf("source.Build() error = %v", err)
	}
	if s, ok := got.(*testSource); !ok || s.ID() != "pg" {
		t.Errorf("source.Build() = %#v, want *testSource with the id pg", got)
	}
	_, err = source.Build(otherConfig{SourceBase: config.SourceBase{Type: testType}})
	const wantErr = "pgsource_test: unexpected configuration type pgsource_test.otherConfig"
	if err == nil || err.Error() != wantErr {
		t.Errorf("source.Build() error = %v, want %q", err, wantErr)
	}
}

func TestDecode(t *testing.T) {
	var node yaml.Node
	if err := yaml.Load([]byte("type: pgsource_test\nid: pg\nport: 5433\nname: n\n"),
		&node); err != nil {
		t.Fatalf("yaml.Load() error = %v", err)
	}
	got, err := pgsource.Decode[testConfig](&node)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	want := testConfig{SourceBase: config.SourceBase{Type: testType, ID: "pg"},
		Config: pgconn.Config{Port: ptr(5433)}, Name: "n"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Decode() = %+v, want %+v", got, want)
	}
	var unknown yaml.Node
	if err := yaml.Load([]byte("type: pgsource_test\nid: pg\nunknown: 1\n"),
		&unknown); err != nil {
		t.Fatalf("yaml.Load() error = %v", err)
	}
	if _, err := pgsource.Decode[testConfig](&unknown); err != nil {
		t.Errorf("Decode() of an unknown key error = %v, want nil", err)
	}
	got, err = pgsource.Decode[testConfig](&unknown, yaml.WithKnownFields())
	if err == nil {
		t.Errorf("Decode() of an unknown key with WithKnownFields = %+v, want an error",
			got)
	}
}
