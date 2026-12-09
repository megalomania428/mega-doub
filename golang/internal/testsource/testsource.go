// cspell:ignore testsource

// Package testsource registers the source type test. Only test files import it, so the
// registry of the binary holds files and the PostgreSQL types, and test exists only in
// the tests.
package testsource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/source"
)

// Type is the name of the source type.
const Type = "test"

// Source is the configuration of the source type. Fail, Skip and Wait choose another
// outcome of the run than the file, see runner.Run.
type Source struct {
	config.SourceBase `yaml:",inline"`
	Path              string     `yaml:"path"`
	Token             secret.Ref `yaml:"token,omitempty"`
	// Fail is the text of the error of the run.
	Fail string `yaml:"fail,omitempty"`
	// Skip is the reason of the skip of the run.
	Skip string `yaml:"skip,omitempty"`
	// Wait makes the run wait for the end of its context.
	Wait bool `yaml:"wait,omitempty"`
}

// Validate reports a missing id and a relative path, problems about the whole source
// and about one of its keys.
func (s Source) Validate() []config.Problem {
	var problems []config.Problem
	if s.ID == "" {
		problems = append(problems, config.Problem{Message: "id is required"})
	}
	if !strings.HasPrefix(s.Path, "/") {
		problems = append(problems,
			config.Problem{Path: "path", Message: "path must be absolute"})
	}
	return problems
}

var once sync.Once

// Register registers the source type in the configuration and in the source registry;
// the calls after the first one do nothing, both registries panic on a repeated type.
func Register() {
	once.Do(func() {
		config.Register(Type, decode)
		source.Register(Type, build)
	})
}

// decode builds the source from its node with the options of the loader.
func decode(node *yaml.Node, opts ...yaml.Option) (config.SourceConfig, error) {
	var s Source
	if err := node.Load(&s, opts...); err != nil {
		return nil, err
	}
	return s, nil
}

// build makes the source of a configuration that decode returned.
func build(cfg config.SourceConfig) (source.Source, error) {
	s, ok := cfg.(Source)
	if !ok {
		return nil, fmt.Errorf("test: unexpected configuration type %T", cfg)
	}
	return runner{cfg: s}, nil
}

// runner is the source of a configuration.
type runner struct {
	cfg Source
}

// ID returns the identifier of the source.
func (r runner) ID() string {
	return r.cfg.ID
}

// Run waits for the end of ctx with Wait, skips with Skip or fails with Fail. Otherwise
// it writes the file Path, without its leading slash, below dst with Path as content.
func (r runner) Run(ctx context.Context, _ *source.Runtime, dst string) (
	*source.Report, error) {
	switch {
	case r.cfg.Wait:
		<-ctx.Done()
		return nil, ctx.Err()
	case r.cfg.Skip != "":
		return nil, &source.SkipError{Reason: r.cfg.Skip}
	case r.cfg.Fail != "":
		return nil, errors.New(r.cfg.Fail)
	}
	name := filepath.Join(dst, strings.TrimPrefix(r.cfg.Path, "/"))
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return nil, err
	}
	data := []byte(r.cfg.Path)
	if err := os.WriteFile(name, data, 0o600); err != nil {
		return nil, err
	}
	return &source.Report{Files: 1, Bytes: int64(len(data))}, nil
}
