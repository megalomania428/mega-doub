// Package hook is documented in hook.go.
package hook

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// markerVersion is the version of the content of a marker.
const markerVersion = 1

// markerExt ends the name of a marker file.
const markerExt = ".json"

// markerData is the content of a marker: the scope of a guard that may stay frozen and
// what its post hook needs.
type markerData struct {
	Version    int               `json:"version"`
	Instance   string            `json:"instance"`
	RunID      string            `json:"run_id"`
	Target     string            `json:"target"`
	Source     string            `json:"source"`
	Started    time.Time         `json:"started"`
	Post       markerHook        `json:"post"`
	TargetVars map[string]string `json:"target_vars"`
	Vars       map[string]string `json:"vars"`
	Masks      []string          `json:"masks"`
}

// markerHook is the post hook in a marker with the keys and the effective values of the
// configuration.
type markerHook struct {
	Command []string `json:"command"`
	Timeout string   `json:"timeout"`
	Retries int      `json:"retries"`
	RunOn   string   `json:"run_on"`
	Sudo    bool     `json:"sudo"`
	Env     []string `json:"env"`
}

// hook returns the post hook of the marker.
func (h markerHook) hook() (Hook, error) {
	timeout, err := time.ParseDuration(h.Timeout)
	if err != nil {
		return Hook{}, fmt.Errorf("post hook: timeout: %w", err)
	}
	if timeout <= 0 {
		return Hook{}, fmt.Errorf("post hook: timeout %s is not positive", timeout)
	}
	// A null or a missing run_on reads as an empty string, which the writer never
	// stores and which would run a local post on the target.
	if h.RunOn != RunOnLocal && h.RunOn != RunOnTarget {
		return Hook{}, fmt.Errorf("post hook: run_on %q is not %s or %s", h.RunOn,
			RunOnLocal, RunOnTarget)
	}
	post := Hook{Command: h.Command, Timeout: timeout, Retries: h.Retries, RunOn: h.RunOn,
		Sudo: h.Sudo, Env: h.Env}
	if err := post.validate(); err != nil {
		return Hook{}, fmt.Errorf("post hook: %w", err)
	}
	return post, nil
}

// marker is the marker file of a guard.
type marker struct {
	path    string
	started time.Time
	// written is the content of the last write.
	written []byte
}

// markerPath returns the path of the marker of a scope in dir; source is empty for the
// scope of a target.
func markerPath(dir, target, source string) string {
	if source == "" {
		return filepath.Join(dir, target+markerExt)
	}
	return filepath.Join(dir, target, source+markerExt)
}

// checkMarkerName reports a target or a source, named by kind, that is not a name of a
// file that Recover reads.
func checkMarkerName(kind, name string) error {
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("marker: %s %q is not a file name", kind, name)
	}
	return nil
}

// orEmpty returns s, or an empty slice for nil, so that JSON holds [] and not null.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// markerContent returns the content of the marker of g with the variables and the masks
// in force. The masks are sorted without repeats, so a renew hook that declares the same
// mask again does not change the content.
func (g *Guard) markerContent() ([]byte, error) {
	s := g.opts.scope
	h := g.opts.post
	g.mu.Lock()
	vars, masks := maps.Clone(g.vars), slices.Clone(g.masks)
	g.mu.Unlock()
	slices.Sort(masks)
	masks = slices.Compact(masks)
	targetVars := g.opts.targetVars
	if targetVars == nil {
		targetVars = map[string]string{}
	}
	data := markerData{Version: markerVersion, Instance: s.Instance, RunID: s.RunID,
		Target: s.Target, Source: s.Source, Started: g.marker.started,
		Post: markerHook{Command: h.Command, Timeout: h.timeout().String(),
			Retries: h.Retries, RunOn: cmp.Or(h.RunOn, RunOnTarget), Sudo: h.Sudo,
			Env: orEmpty(h.Env)},
		TargetVars: targetVars, Vars: vars, Masks: orEmpty(masks)}
	if err := checkUTF8(data); err != nil {
		return nil, err
	}
	content, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("marker: %w", err)
	}
	return append(content, '\n'), nil
}

// checkUTF8 reports a string of the marker content that is not valid UTF-8, which
// json.Marshal would silently replace with U+FFFD. The error does not hold the value.
func checkUTF8(d markerData) error {
	var bad []string
	check := func(what string, values ...string) {
		for _, v := range values {
			if !utf8.ValidString(v) {
				bad = append(bad, what)
				return
			}
		}
	}
	check("instance, run id, target or source", d.Instance, d.RunID, d.Target,
		d.Source)
	check("post command", d.Post.Command...)
	check("post env", d.Post.Env...)
	check("mask", d.Masks...)
	for _, m := range []struct {
		what string
		vars map[string]string
	}{{"target variable", d.TargetVars}, {"variable", d.Vars}} {
		for name, value := range m.vars {
			check(m.what+" name", name)
			check(m.what+" value", value)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	slices.Sort(bad)
	return fmt.Errorf("marker: not valid UTF-8 in: %s", strings.Join(slices.Compact(bad),
		", "))
}

// publishMarker writes the first marker of g, if there is one. An existing marker is an
// error and stays as it is.
func (g *Guard) publishMarker() error {
	if g.marker == nil {
		return nil
	}
	g.marker.started = time.Now().UTC()
	content, err := g.markerContent()
	if err != nil {
		return err
	}
	if err := checkSourceDir(g.marker.path, g.opts.scope.Source); err != nil {
		return err
	}
	if err := writeMarker(g.marker.path, content, false); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("marker %s: post of a previous run is not recovered",
				g.marker.path)
		}
		return fmt.Errorf("marker: %w", err)
	}
	g.marker.written = content
	return nil
}

// checkSourceDir reports a directory of the target that is not a real directory, for
// the marker of a source at path. Recover does not follow a link there, so a marker
// behind it would never be recovered.
func checkSourceDir(path, source string) error {
	if source == "" {
		return nil
	}
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("marker: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("marker: %s is not a real directory", dir)
	}
	return nil
}

// updateMarker rewrites the marker of g, if there is one, when its content differs from
// the last write.
func (g *Guard) updateMarker() error {
	if g.marker == nil {
		return nil
	}
	content, err := g.markerContent()
	if err != nil {
		return err
	}
	if bytes.Equal(content, g.marker.written) {
		return nil
	}
	if err := writeMarker(g.marker.path, content, true); err != nil {
		return fmt.Errorf("marker: %w", err)
	}
	g.marker.written = content
	return nil
}

// removeMarker removes the marker of g, if there is one.
func (g *Guard) removeMarker() error {
	if g.marker == nil {
		return nil
	}
	if err := removeFile(g.marker.path); err != nil {
		return fmt.Errorf("marker: %w", err)
	}
	return nil
}

// writeMarker writes content to path through a temporary file with the mode 0600 in the
// same directory and syncs the directory. Missing directories get the mode 0700, an
// existing one keeps its mode. With replace an existing file gives way; without it an
// existing file is an error that matches fs.ErrExist and stays as it is.
func writeMarker(path string, content []byte, replace bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	temp := file.Name()
	// After a rename the temporary file is gone, after a link it is the second name.
	defer func() {
		_ = os.Remove(temp)
	}()
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if replace {
		err = os.Rename(temp, path)
	} else {
		err = os.Link(temp, path)
	}
	if err != nil {
		return err
	}
	// The sync of the directory also makes the removal of the second name durable.
	_ = os.Remove(temp)
	if err := syncDir(dir); err != nil {
		if !replace {
			// A failed first write leaves no marker behind.
			_ = os.Remove(path)
		}
		return err
	}
	return nil
}

// removeFile removes the file at path and syncs its directory. A file that is already
// gone, as post or another process removed it, counts as removed. A failed sync after
// the removal is not an error: post already ran, and a marker that a crash brings back
// only repeats post at recovery.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = syncDir(filepath.Dir(path))
	return nil
}

// syncDir makes the entries of the directory dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

// readMarker reads the marker at path, which must be a regular file and not a symbolic
// link. A marker of another version, an unknown field, data after the marker and a
// field of a wrong type are errors.
func readMarker(path string) (*markerData, error) {
	return readMarkerAs[markerData](path, markerVersion)
}

// readMarkerAs reads the content of the version version, as readMarker reads a marker.
func readMarkerAs[T any](path string, version int) (*T, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	content, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(content, &head); err != nil {
		return nil, err
	}
	if head.Version != version {
		return nil, fmt.Errorf("unknown version %d", head.Version)
	}
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.DisallowUnknownFields()
	var data T
	// json.Unmarshal of the version above already rejects data after the marker.
	if err := dec.Decode(&data); err != nil {
		return nil, err
	}
	return &data, nil
}
