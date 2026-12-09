// Package rclonex is documented in rclonex.go.
package rclonex

import (
	"sync"

	"github.com/rclone/rclone/fs"
)

// The blocks of fs.OptionsRegistry that GlobalOptions describes.
const (
	blockMain   = "main"
	blockFilter = "filter"
)

// Option is an option of a backend of rclone.
type Option struct {
	Name string

	// Provider is the comma separated list of the providers that have the option, empty
	// for all of them; a leading ! means all the providers but the listed ones.
	Provider string

	// Default is the default value as rclone prints it.
	Default string

	Required   bool
	IsPassword bool
	Sensitive  bool
	Advanced   bool
}

// Backend is a backend of rclone with its options in the order of the registration. A
// name of an option repeats when the option differs for different providers.
type Backend struct {
	Name    string
	Options []Option
}

// Lookup returns all the options of the backend with the name in the order of the
// registration, nil for an unknown name.
func (b Backend) Lookup(name string) []Option {
	var found []Option
	for _, opt := range b.Options {
		if opt.Name == name {
			found = append(found, opt)
		}
	}
	return found
}

// GlobalOption is a global option of rclone from the block main or filter.
type GlobalOption struct {
	Block string
	Name  string

	// Type is the type of the value as rclone names it, like int, bool or SizeSuffix.
	Type string

	// Default is the default value as rclone prints it.
	Default string
}

// Backends returns the backends of rclone by name, the aliases included. The result is
// built once for the process and shared: the callers do not change it.
func Backends() map[string]Backend {
	return backends()
}

// GlobalOptions returns the global options of rclone from the blocks main and filter by
// name. The result is built once for the process and shared: the callers do not change
// it.
func GlobalOptions() map[string]GlobalOption {
	return globalOptions()
}

// backends builds the result of Backends from fs.Registry.
var backends = sync.OnceValue(func() map[string]Backend {
	described := make(map[string]Backend, len(fs.Registry))
	for _, info := range fs.Registry {
		options := make([]Option, 0, len(info.Options))
		for i := range info.Options {
			opt := plain(&info.Options[i])
			options = append(options, Option{
				Name:       opt.Name,
				Provider:   opt.Provider,
				Default:    opt.String(),
				Required:   opt.Required,
				IsPassword: opt.IsPassword,
				Sensitive:  opt.Sensitive,
				Advanced:   opt.Advanced,
			})
		}
		described[info.Name] = Backend{Name: info.Name, Options: options}
	}
	return described
})

// globalOptions builds the result of GlobalOptions from fs.OptionsRegistry.
var globalOptions = sync.OnceValue(func() map[string]GlobalOption {
	described := map[string]GlobalOption{}
	for _, block := range []string{blockMain, blockFilter} {
		info := fs.OptionsRegistry[block]
		for i := range info.Options {
			opt := plain(&info.Options[i])
			described[opt.Name] = GlobalOption{
				Block:   block,
				Name:    opt.Name,
				Type:    opt.Type(),
				Default: opt.String(),
			}
		}
	}
	return described
})

// plain returns a copy of the option without the value that a flag or the environment
// may have set, so that String and Type of the copy describe the default.
func plain(opt *fs.Option) *fs.Option {
	cp := *opt
	cp.Value = nil
	return &cp
}
