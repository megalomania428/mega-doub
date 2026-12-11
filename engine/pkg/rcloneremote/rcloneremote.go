// cspell:ignore configstruct fichier internxt rclonex rcloneremote

// Package rcloneremote opens the remote storage of rclone in a section of the config in
// memory and keeps its OAuth token in a file between runs. It takes plain values and
// knows no sources.
package rcloneremote

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/config/obscure"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
)

// keyType is the key of the section that names the backend.
const keyType = "type"

// errNotDirectory is the error of Open when the path is a file.
var errNotDirectory = errors.New("path is not a directory")

// revealed lists the options that a backend reveals without rclone marking them
// IsPassword; plain lists the IsPassword options that it sends as they are. Only the
// values of revealed are obscured.
var (
	revealed = map[string][]string{
		"internxt": {"mnemonic"},
	}
	plain = map[string][]string{
		"fichier": {"file_password", "folder_password"},
	}
)

// Option is an option of New.
type Option func(*options)

type options struct {
	options   map[string]string
	secrets   map[string]string
	tokenFile string
}

// WithOptions sets the options of the backend, which go to rclone as they are.
func WithOptions(values map[string]string) Option {
	return func(o *options) {
		o.options = maps.Clone(values)
	}
}

// WithSecrets sets the resolved values of the secrets of the backend. The options that
// the backend reveals go to rclone obscured; the option token is the OAuth token of the
// token file.
func WithSecrets(values map[string]string) Option {
	return func(o *options) {
		o.secrets = maps.Clone(values)
	}
}

// WithTokenFile sets the path of the file of the token. It is required with the secret
// token and unused without it.
func WithTokenFile(path string) Option {
	return func(o *options) {
		o.tokenFile = path
	}
}

// Remote is the remote storage of rclone, not safe for concurrent use. The calls go as
// New, rclonex.Open with Masks, Open, the work, then Close and SaveToken on any outcome
// of the work, then Close of session.
type Remote struct {
	typ string

	// values are the values of the section without the type: the options, the secrets
	// with the obscured values and the chosen token.
	values map[string]string

	masks    []string
	warnings []string
	token    *token

	// section is the name of the section after Open, f is the open Fs.
	section string
	f       fs.Fs
	closed  bool

	// final is the token of the section at Close.
	final string
}

// New checks the type and the names of the values, obscures the secrets that the backend
// reveals, reads the token file and builds the masks. Open alone changes the config.
func New(typ string, opts ...Option) (*Remote, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	backend, ok := rclonex.Backends()[typ]
	if !ok {
		return nil, fmt.Errorf("unknown rclone backend %q", typ)
	}
	info, err := fs.Find(typ)
	if err != nil {
		return nil, fmt.Errorf("unknown rclone backend %q", typ)
	}
	r := &Remote{typ: typ, values: map[string]string{}}
	for _, name := range slices.Sorted(maps.Keys(o.options)) {
		if err := checkName(name, o.secrets); err != nil {
			return nil, err
		}
		if err := checkValue(info, name, o.options[name]); err != nil {
			return nil, err
		}
		r.values[name] = o.options[name]
	}
	for _, name := range slices.Sorted(maps.Keys(o.secrets)) {
		value := o.secrets[name]
		if err := checkName(name, nil); err != nil {
			return nil, err
		}
		if err := checkValue(info, name, value); err != nil {
			return nil, err
		}
		r.masks = append(r.masks, secretMasks(info, name, value)...)
		if name == keyToken {
			continue
		}
		if value != "" && obscured(backend, name) {
			value, err = obscure.Obscure(value)
			if err != nil {
				return nil, fmt.Errorf("obscure rclone option %q: %w", name, err)
			}
			r.masks = append(r.masks, value)
		}
		r.values[name] = value
	}
	for _, opt := range backend.Options {
		if opt.Required && o.secrets[opt.Name] == "" && obscured(backend, opt.Name) {
			return nil, fmt.Errorf("rclone option %q is required", opt.Name)
		}
	}
	if secret, ok := o.secrets[keyToken]; ok {
		if o.tokenFile == "" {
			return nil, errors.New("the file of the rclone token is required")
		}
		r.token = r.read(o.tokenFile, secret)
		if r.token.saved != "" {
			r.masks = append(r.masks, r.token.saved)
			r.masks = append(r.masks, tokenMasks(r.token.saved)...)
		}
		r.values[keyToken] = r.token.chosen()
	}
	r.masks = compact(quotedMasks(r.masks))
	return r, nil
}

// checkName rejects the names that are not options of a backend: the type, the names
// with a dot, which rclone reads as global.<option> or override.<option>, and a name
// that is also a secret.
func checkName(name string, secrets map[string]string) error {
	if name == keyType || strings.Contains(name, ".") {
		return fmt.Errorf("rclone option %q is not allowed", name)
	}
	if _, ok := secrets[name]; ok {
		return fmt.Errorf("rclone option %q is set both as an option and as a secret", name)
	}
	return nil
}

// checkValue parses a non-empty value by the type of the option, so that rclone never
// puts the value into its error. An unknown option and one without a default are not
// checked.
func checkValue(info *fs.RegInfo, name, value string) error {
	opt := info.Options.Get(name)
	if value == "" || opt == nil || opt.Default == nil {
		return nil
	}
	if _, err := configstruct.StringToInterface(opt.Default, value); err != nil {
		return fmt.Errorf("invalid value of rclone option %q", name)
	}
	return nil
}

// obscured tells whether the value of the option goes to rclone obscured: the backend
// reveals it.
func obscured(backend rclonex.Backend, name string) bool {
	if slices.Contains(revealed[backend.Name], name) {
		return true
	}
	if slices.Contains(plain[backend.Name], name) {
		return false
	}
	for _, opt := range backend.Lookup(name) {
		if opt.IsPassword {
			return true
		}
	}
	return false
}

// Masks returns the masks for the session of rclonex and the logs: the values of the
// secrets, their obscured forms, their parts and both tokens.
func (r *Remote) Masks() []string {
	return slices.Clone(r.masks)
}

// Warnings returns the warnings for Report.Warnings, such as an invalid token file.
func (r *Remote) Warnings() []string {
	return slices.Clone(r.warnings)
}

// MaskError returns err with the masks of the remote applied to its text.
func (r *Remote) MaskError(err error) error {
	return maskError(err, r.masks)
}

// Open puts the remote into the section of the rclone config and opens the path in
// it. A path that is a file is an error. After an error the section stays until Close,
// as the backend may have set a token.
func (r *Remote) Open(ctx context.Context, section, path string) (fs.Fs, error) {
	if r.section != "" || r.closed {
		return nil, errors.New("rclone remote is already open or closed")
	}
	if section == "" {
		return nil, errors.New("the name of the rclone section is required")
	}
	r.section = section
	config.FileSetValue(section, keyType, r.typ)
	for _, name := range slices.Sorted(maps.Keys(r.values)) {
		config.FileSetValue(section, name, r.values[name])
	}
	f, err := fs.NewFs(ctx, section+":"+path)
	if f != nil {
		r.f = f
	}
	if errors.Is(err, fs.ErrorIsFile) {
		return nil, errNotDirectory
	}
	if err != nil {
		return nil, r.MaskError(err)
	}
	return f, nil
}

// Close shuts the open Fs down, keeps the token of the section for SaveToken and deletes
// the section. A repeated Close does nothing.
func (r *Remote) Close(ctx context.Context) error {
	if r.closed {
		return nil
	}
	r.closed = true
	if r.section == "" {
		return nil
	}
	var err error
	if r.f != nil {
		if shutdown := r.f.Features().Shutdown; shutdown != nil {
			err = shutdown(ctx)
		}
	}
	r.final, _ = config.FileGetValue(r.section, keyToken)
	config.Data().DeleteSection(r.section)
	return r.MaskError(err)
}

// currentToken returns the token of the section: the live one before Close, the kept
// one after it.
func (r *Remote) currentToken() string {
	if r.closed {
		return r.final
	}
	current, _ := config.FileGetValue(r.section, keyToken)
	return current
}

// compact drops the empty masks and the repeated ones and sorts the rest.
func compact(masks []string) []string {
	masks = slices.DeleteFunc(masks, func(m string) bool { return m == "" })
	slices.Sort(masks)
	return slices.Compact(masks)
}
