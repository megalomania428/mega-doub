// cspell:ignore azureblob azurefiles chunker hasher netstorage rclonefilter rclonex sftp
// cspell:ignore linkbox oracleobjectstorage protondrive rclonelink webdav

// Package rclone is documented in rclone.go.
package rclone

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonefilter"
	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
	"github.com/megalomania428/mega-doub/internal/project"
	"github.com/megalomania428/mega-doub/pkg/config"
)

// The problems of the remote storage, the path and the filters.
const (
	msgRequired     = "is required"
	msgUnknown      = "unknown rclone backend"
	msgForbidden    = "is not allowed for rclone sources"
	msgNoOption     = "unknown option of the backend"
	msgSecret       = "is a secret option, move it to remote.secrets"
	msgBoth         = "is set in both remote.options and remote.secrets"
	msgNUL          = "must not contain NUL"
	msgPath         = "must not contain NUL or a line break"
	msgFilterSyntax = "must be one of rclone, regexp"
)

// msgUnsupported is the problem of a backend that wraps another remote, after the name
// of the backend.
const msgUnsupported = "backend %s is not supported as a source"

// The warnings with the settings of the target.
var (
	msgSSH = "rclone runs inside the " + project.Name + " process, " +
		"transport ssh of the target is not used"
	msgSudo = "sudo of the target does not apply to rclone sources"
)

// wrappers are the backends whose storage is another remote of rclone, by remote or
// upstreams: the configuration in memory has no remote they could name.
var wrappers = []string{"alias", "archive", "cache", "chunker", "combine", "compress",
	"crypt", "hasher", "union"}

// forbiddenOptions are the options that read the terminal, run a program, log SDK
// requests, turn symbolic links into .rclonelink files or skip the check of
// certificates; by backend, those under "" apply to any backend.
var forbiddenOptions = map[string][]string{
	"":           {"no_check_certificate"},
	"azureblob":  {"env_auth", "use_az"},
	"azurefiles": {"env_auth", "use_az"},
	"ftp":        {"ask_password"},
	"mega":       {"debug"},
	"s3":         {"sdk_log_mode"},
	"local":      {"links"},
	"sftp":       {"ask_password", "ssh"},
	"webdav":     {"bearer_token_command"},
}

// secretOptions are the options that are secret although rclone does not mark them so,
// by backend; those under "" are of any backend: headers can carry Authorization.
var secretOptions = map[string][]string{
	"":                    {"headers"},
	"linkbox":             {"web_token"},
	"mega":                {"2fa"},
	"oracleobjectstorage": {"sse_customer_key"},
	"protondrive":         {"2fa"},
	"s3":                  {"ibm_api_key"},
	"shade":               {"token"},
}

// addressOptions are the options whose value is an address that can carry a password
// before @, as user:pass@host: such a value is secret.
var addressOptions = map[string][]string{
	"ftp":    {"http_proxy", "socks_proxy"},
	"http":   {"url"},
	"sftp":   {"http_proxy", "socks_proxy"},
	"webdav": {"url"},
}

// requiredSecrets are the options the backend reveals with fs.Fatalf, which exits the
// process, when they are not set.
var requiredSecrets = map[string][]string{
	"netstorage": {"secret"},
}

// plainKey matches a key that a path joins after a dot, as config does.
var plainKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// schemePrefix matches the scheme of an address with its //, or the // alone.
var schemePrefix = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:)?//`)

// joinKey appends a mapping key to path as config does: a name of letters, digits, _
// and - after a dot, any other name quoted in brackets.
func joinKey(path, name string) string {
	if !plainKey.MatchString(name) {
		return path + "[" + strconv.Quote(name) + "]"
	}
	return path + "." + name
}

// Validate checks the fields of the source in the order of the schema, one problem per
// path; the messages leave out the values of the options and of the secrets.
func (c Config) Validate() []config.Problem {
	problems := c.Remote.validate()
	if strings.ContainsAny(c.Path, "\x00\r\n") {
		problems = append(problems, config.Problem{Path: "path", Message: msgPath})
	}
	syntax := rclonefilter.SyntaxRclone
	if c.FilterSyntax != nil {
		syntax = rclonefilter.Syntax(*c.FilterSyntax)
	}
	if syntax != rclonefilter.SyntaxRclone && syntax != rclonefilter.SyntaxRegexp {
		problems = append(problems, config.Problem{Path: "filter_syntax",
			Message: msgFilterSyntax})
	} else {
		// Check fails only for an unknown syntax, which is excluded above.
		filterProblems, _ := rclonefilter.Check(syntax, c.Filters)
		for _, p := range filterProblems {
			problems = append(problems, config.Problem{
				Path: "filters[" + strconv.Itoa(p.Index) + "]", Message: p.Message})
		}
	}
	return append(problems, flagProblems(c.Flags)...)
}

// validate checks the backend and the names of its options by the description of
// rclonex; the options of an unknown backend are not checked.
func (r Remote) validate() []config.Problem {
	var problems []config.Problem
	backend, known := rclonex.Backends()[r.Type]
	switch {
	case r.Type == "":
		return []config.Problem{{Path: "remote.type", Message: msgRequired}}
	case slices.Contains(wrappers, r.Type):
		return []config.Problem{{Path: "remote.type",
			Message: fmt.Sprintf(msgUnsupported, r.Type)}}
	case !known:
		return []config.Problem{{Path: "remote.type", Message: msgUnknown}}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Options)) {
		msg := r.optionProblem(backend, name)
		if msg == "" {
			// A null or an empty reference, which the secrets skip, sets nothing.
			if r.Secrets[name] != "" {
				msg = msgBoth
			} else if strings.Contains(r.Options[name], "\x00") {
				msg = msgNUL
			}
		}
		if msg != "" {
			problems = append(problems, config.Problem{
				Path: joinKey("remote.options", name), Message: msg})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Secrets)) {
		msg := r.nameProblem(backend, name)
		if _, ok := r.Options[name]; ok && msg == "" && r.Secrets[name] != "" {
			msg = msgBoth
		}
		if msg != "" {
			problems = append(problems, config.Problem{
				Path: joinKey("remote.secrets", name), Message: msg})
		}
	}
	// The option is set only by a reference that is not empty: options cannot hold it.
	for _, name := range requiredSecrets[r.Type] {
		path := joinKey("remote.secrets", name)
		hasProblem := slices.ContainsFunc(problems, func(p config.Problem) bool {
			return p.Path == path
		})
		if r.Secrets[name] == "" && !hasProblem {
			problems = append(problems, config.Problem{Path: path, Message: msgRequired})
		}
	}
	return problems
}

// nameProblem returns the problem of the name of an option in options or secrets: a
// forbidden or an unknown option, or "".
func (r Remote) nameProblem(backend rclonex.Backend, name string) string {
	switch {
	case slices.Contains(forbiddenOptions[""], name),
		slices.Contains(forbiddenOptions[r.Type], name):
		return msgForbidden
	case backend.Lookup(name) == nil:
		return msgNoOption
	}
	return ""
}

// optionProblem returns the problem of an option in options: that of nameProblem, a
// secret option of any provider or of secretOptions, an address with a password, or "".
func (r Remote) optionProblem(backend rclonex.Backend, name string) string {
	if msg := r.nameProblem(backend, name); msg != "" {
		return msg
	}
	if slices.Contains(secretOptions[""], name) ||
		slices.Contains(secretOptions[r.Type], name) ||
		slices.Contains(addressOptions[r.Type], name) && hasPassword(name, r.Options[name]) {
		return msgSecret
	}
	for _, opt := range backend.Lookup(name) {
		if opt.IsPassword || opt.Sensitive {
			return msgSecret
		}
	}
	return ""
}

// hasPassword reports whether the address has a password: a colon before the first @
// for socks_proxy, as rclone takes it, else before the last @ after an optional scheme.
func hasPassword(name, address string) bool {
	if name == "socks_proxy" {
		user, _, ok := strings.Cut(address, "@")
		return ok && strings.Contains(user, ":")
	}
	address = schemePrefix.ReplaceAllString(address, "")
	i := strings.LastIndex(address, "@")
	return i >= 0 && strings.Contains(address[:i], ":")
}

// TargetWarnings warns that rclone works inside the process of mega-doub: the ssh
// transport and the sudo of the target do not apply to it.
func (c Config) TargetWarnings(target *config.TargetSettings) []config.Problem {
	switch {
	case target.Transport == "ssh":
		return []config.Problem{{Message: msgSSH}}
	case target.Transport == "local" && target.Sudo:
		return []config.Problem{{Message: msgSudo}}
	}
	return nil
}
