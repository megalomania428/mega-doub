// cspell:ignore configmap oauthutil rclonex rcloneremote seafile

package rcloneremote

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rclone/rclone/backend/overview"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/lib/oauthutil"
	"golang.org/x/oauth2"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
)

// failingBackend is a backend whose NewFs returns an Fs together with an error, as
// the backend seafile does; failingShutdowns counts the calls of the Shutdown of that Fs.
const failingBackend = "failing"

var failingShutdowns atomic.Int32

type failingFs struct {
	fs.Fs
}

func (failingFs) Features() *fs.Features {
	return &fs.Features{Shutdown: func(context.Context) error {
		failingShutdowns.Add(1)
		return nil
	}}
}

func init() {
	fs.Register(&fs.RegInfo{
		Name:        failingBackend,
		Description: "A backend of the tests",
		Overview:    new(overview.BackendConfig),
		NewFs: func(_ context.Context, _, _ string, m configmap.Mapper) (fs.Fs, error) {
			pass, _ := m.Get("pass")
			return failingFs{}, errors.New("failed with " + pass)
		},
	})
}

// openSession opens a session of rclonex and closes it at the end of the test.
func openSession(t *testing.T) *rclonex.Session {
	t.Helper()
	s, err := rclonex.Open(context.Background())
	if err != nil {
		t.Fatalf("rclonex.Open() error = %v", err)
	}
	t.Cleanup(func() {
		_ = s.Close()
	})
	return s
}

// memoryRoot is a bucket of the backend memory of its own for the test, also in a
// repeated run with -count: the backend keeps the buckets in a variable of the process.
func memoryRoot(t *testing.T) string {
	return "rcloneremote-" + strings.ToLower(filepath.Base(filepath.Dir(t.TempDir())))
}

// hasSection tells whether the config of rclone has the section.
func hasSection(section string) bool {
	return config.Data().HasSection(section)
}

// closedPort returns a port of the loopback interface where nothing listens.
func closedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// tokenJSON returns the token with the access token as rclone keeps it in a section.
func tokenJSON(t *testing.T, access string) string {
	t.Helper()
	data, err := json.Marshal(&oauth2.Token{AccessToken: access, TokenType: "Bearer"})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// putToken writes a new token with the access token to the section the way a backend
// does it on a refresh: oauthutil.PutToken on the config map of the section.
func putToken(t *testing.T, section, access string) {
	t.Helper()
	_, _, _, m, err := fs.ConfigFs(section + ":")
	if err != nil {
		t.Fatalf("ConfigFs() error = %v", err)
	}
	tok := &oauth2.Token{AccessToken: access, TokenType: "Bearer"}
	if err := oauthutil.PutToken(section, m, tok, false); err != nil {
		t.Fatalf("PutToken() error = %v", err)
	}
}

// checkMasks fails the test when a value is not among the masks.
func checkMasks(t *testing.T, masks []string, values ...string) {
	t.Helper()
	for _, v := range values {
		if !slices.Contains(masks, v) {
			t.Errorf("masks %q miss %q", masks, v)
		}
	}
}

// checkNotRewritten calls SaveToken once more and checks that it reports nothing and
// leaves the file at path as it was when before was taken.
func checkNotRewritten(t *testing.T, r *Remote, path string, before os.FileInfo) {
	t.Helper()
	if saved, err := r.SaveToken(); saved || err != nil {
		t.Errorf("repeated SaveToken() = %v, %v, want false, nil", saved, err)
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("token file is written again: %v, %v", after, err)
	}
}
