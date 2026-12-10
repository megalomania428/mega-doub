// cspell:ignore rcloneremote

// Package rcloneremote is documented in rcloneremote.go.
package rcloneremote

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// keyToken is the option of the OAuth token of rclone.
const keyToken = "token"

// maxTokenFile is the size of the largest token file that is read; a larger one is
// invalid.
const maxTokenFile = 1 << 20

// The state of the token file that New found.
const (
	fileAbsent = iota
	fileMatch
	fileMismatch
	// fileInvalid is a regular file that was read and has bad content or is too large.
	fileInvalid
	// fileOther is a path that is not a regular file; it is never removed.
	fileOther
	// fileUnreadable is a path that could not be checked or read; it is never removed.
	fileUnreadable
)

// tokenData is the content of the token file.
type tokenData struct {
	// Fingerprint is the SHA-256 of the value of the secret token in hex.
	Fingerprint string `json:"fingerprint"`

	// Token is the token as rclone keeps it in the section.
	Token string `json:"token"`
}

// token is the OAuth token of the remote and its file.
type token struct {
	path   string
	secret string
	state  int

	// saved is the token of the file, warning is the warning about the file.
	saved   string
	warning string

	// written is the last token that SaveToken wrote.
	written string
}

// errTooLarge is the error of readFile for a file over maxTokenFile.
var errTooLarge = errors.New("the token file is too large")

// fingerprint returns the fingerprint of the value of the secret token.
func fingerprint(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// invalidWarning and uncheckedWarning are the warnings about the path of the token file.
func invalidWarning(path string) string {
	return fmt.Sprintf(
		"rclone token file %s is invalid, the token from secrets is used", path)
}

func uncheckedWarning(path string) string {
	return fmt.Sprintf(
		"rclone token file %s cannot be checked, the token from secrets is used", path)
}

// readToken reads the token file at path for the value of the secret token.
func readToken(path, secret string) *token {
	t := &token{path: path, secret: secret}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return t
	}
	t.warning = invalidWarning(path)
	if err != nil {
		t.state = fileUnreadable
		t.warning = uncheckedWarning(path)
		return t
	}
	if !info.Mode().IsRegular() {
		t.state = fileOther
		return t
	}
	data, err := readFile(path)
	if err != nil {
		t.state = fileInvalid
		if !errors.Is(err, errTooLarge) {
			t.state = fileUnreadable
			t.warning = fmt.Sprintf(
				"rclone token file %s cannot be read, the token from secrets is used", path)
		}
		return t
	}
	t.state = fileInvalid
	var content tokenData
	if json.Unmarshal(data, &content) != nil || !validFingerprint(content.Fingerprint) ||
		content.Token == "" {
		return t
	}
	t.warning = ""
	t.saved = content.Token
	if content.Fingerprint == fingerprint(secret) {
		t.state = fileMatch
	} else {
		t.state = fileMismatch
	}
	return t
}

// validFingerprint tells whether s is a fingerprint as fingerprint writes it: SHA-256 in
// lowercase hex.
func validFingerprint(s string) bool {
	sum, err := hex.DecodeString(s)
	return err == nil && len(sum) == sha256.Size && hex.EncodeToString(sum) == s
}

// readFile reads at most maxTokenFile bytes of the file at path; a larger file is an
// error.
func readFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = file.Close()
	}()
	data, err := io.ReadAll(io.LimitReader(file, maxTokenFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxTokenFile {
		return nil, errTooLarge
	}
	return data, nil
}

// chosen returns the token for rclone: the saved one when its fingerprint matches, the
// value of the secret otherwise.
func (t *token) chosen() string {
	if t.state == fileMatch {
		return t.saved
	}
	return t.secret
}

// SaveToken saves the token of the section if it differs from the one the next run takes:
// the last written, else the matching file's, else the secret. A path that is not a
// regular file is an error unless the secret is next.
func (r *Remote) SaveToken() (bool, error) {
	t := r.token
	if t == nil || r.section == "" {
		return false, nil
	}
	current := r.currentToken()
	known := t.known()
	next := known
	if next == "" {
		next = t.chosen()
	}
	absent, pathErr := r.checkPath()
	switch {
	case current == next && (pathErr == nil || known == ""):
		return r.unchanged(current, absent)
	case pathErr != nil:
		return false, pathErr
	case current != "":
		return r.write(current)
	}
	return false, r.removeKnown(known, absent)
}

// known returns the token of the file of this Remote: the last written one, else the one
// of the matching file, empty without such a file.
func (t *token) known() string {
	if t.written == "" && t.state == fileMatch {
		return t.saved
	}
	return t.written
}

// unchanged handles the token that the next run takes: it rewrites the file of this
// Remote if it is gone, and removes a stale or invalid file of New if it is still there.
// An empty token removes nothing.
func (r *Remote) unchanged(current string, absent bool) (bool, error) {
	t := r.token
	if current == "" {
		return false, nil
	}
	if absent && current == t.known() {
		return r.write(current)
	}
	if t.state != fileMismatch && t.state != fileInvalid {
		return false, nil
	}
	if now := r.reread(); now.state != fileMismatch && now.state != fileInvalid {
		return false, nil
	}
	if err := r.removeFile(); err != nil {
		return false, err
	}
	t.state = fileAbsent
	return false, nil
}

// checkPath tells whether the token file is absent. A path that is not a regular file or
// cannot be checked gives its warning once and an error.
func (r *Remote) checkPath() (bool, error) {
	info, err := os.Lstat(r.token.path)
	switch {
	case err == nil && info.Mode().IsRegular():
		return false, nil
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil:
		r.warn(uncheckedWarning(r.token.path))
		return false, errors.New("rclone token file cannot be checked")
	}
	r.warn(invalidWarning(r.token.path))
	return false, errors.New("rclone token file is not a regular file")
}

// warn adds the warning unless it is there already.
func (r *Remote) warn(text string) {
	if !slices.Contains(r.warnings, text) {
		r.warnings = append(r.warnings, text)
	}
}

// write saves the token; the file is the one of this Remote from then on.
func (r *Remote) write(current string) (bool, error) {
	t := r.token
	data, err := json.Marshal(tokenData{Fingerprint: fingerprint(t.secret), Token: current})
	if err != nil {
		return false, fmt.Errorf("rclone token file: %w", err)
	}
	if err := writeFile(t.path, data); err != nil {
		return false, fmt.Errorf("rclone token file: %w", err)
	}
	t.written, t.saved, t.state = current, "", fileAbsent
	return true, nil
}

// removeKnown handles an empty token: it removes the file of the token known to this
// Remote while it is still a regular file with that token and the fingerprint. Without
// such a file nothing is removed.
func (r *Remote) removeKnown(known string, absent bool) error {
	if known == "" {
		return nil
	}
	if !absent {
		now := r.reread()
		if now.state != fileMatch || now.saved != known {
			return nil
		}
		if err := r.removeFile(); err != nil {
			return err
		}
	}
	t := r.token
	t.written, t.saved, t.state = "", "", fileAbsent
	return nil
}

// removeFile removes the token file; a file that is gone already is not an error.
func (r *Remote) removeFile() error {
	if err := os.Remove(r.token.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("rclone token file: %w", err)
	}
	return nil
}

// reread reads the token file again before SaveToken changes it.
func (r *Remote) reread() *token {
	return r.read(r.token.path, r.token.secret)
}

// read reads the token file and adds the warning of the result once.
func (r *Remote) read(path, secret string) *token {
	t := readToken(path, secret)
	if t.warning != "" {
		r.warn(t.warning)
	}
	return t
}

// writeFile replaces the file at path with data through a temporary file with the mode
// 0600 in the same directory and syncs the directory. New directories get the mode 0700.
func writeFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	published := false
	defer func() {
		if !published {
			_ = os.Remove(name)
		}
	}()
	_, err = temp.Write(data)
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	published = true
	dirFile, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = dirFile.Sync()
	if closeErr := dirFile.Close(); err == nil {
		err = closeErr
	}
	return err
}
