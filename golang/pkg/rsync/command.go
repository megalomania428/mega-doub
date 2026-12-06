// cspell:ignore rsync askpass Kbd

// Package rsync is documented in rsync.go.
package rsync

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// serverAliveInterval is the value of -o ServerAliveInterval, in seconds.
const serverAliveInterval = "30"

// command returns the rsync command of the job without its writers. The excludes stand
// before the args, so that an --include of the user does not win over them, and after
// them, so that a --filter=! in the args does not clear them.
func (j *job) command() transport.Cmd {
	args := slices.Clone(j.exclude)
	args = append(args, j.o.args...)
	args = append(args, j.exclude...)
	// A local copy under sudo would belong to root, whom mega-doub may not be.
	if !j.ssh && j.o.sudo {
		uid, gid := processOwner()
		args = append(args, ownership(j.o.args, uid, gid)...)
	}
	args = append(args, "-R", "--partial-dir="+j.partial, "--stats", "--no-human-readable")
	if j.ssh {
		args = append(args, "-e", j.shell(), "--rsync-path="+j.remoteRsync())
	}
	args = append(args, j.sources()...)
	args = append(args, strings.TrimSuffix(j.dst, "/")+"/")
	return transport.Cmd{Path: j.o.program, Args: args, Env: j.env(),
		Sudo: !j.ssh && j.o.sudo}
}

// directory is a directory of mega-doub that stays out of the copy.
type directory struct {
	title string
	// path is the clean path as configured, real the path without symbolic links,
	// empty when it cannot be resolved.
	path, real string
}

// operand is a path of the source as rsync sees it.
type operand struct {
	// raw is the path as configured, full the clean path without the cut /./, real the
	// path without symbolic links, empty when it cannot be resolved.
	raw, full, real string
	// name is the name of the operand in the transfer: the absolute path, or the path
	// below the first /./ with a slash before it.
	name string
	// prefix is the part of the path before the first /./, / without it; it joins name
	// to the file system.
	prefix string
}

// exclusion is an --exclude option with the name it excludes.
type exclusion struct {
	pattern, name string
	dir           directory
	operand       int
}

// newOperand returns the operand of a path.
func newOperand(raw string) operand {
	o := operand{raw: raw, prefix: "/"}
	base, rest, dotted := strings.Cut(raw, "/./")
	o.full = filepath.Clean(strings.Replace(raw, "/./", "/", 1))
	o.name = o.full
	if dotted {
		o.prefix = filepath.Clean("/" + base)
		o.name = filepath.Clean("/" + rest)
	}
	if resolved, err := realPath(o.full); err == nil {
		o.real = resolved
	}
	return o
}

// newDirectory returns the directory of a path.
func newDirectory(title, path string) directory {
	d := directory{title: title, path: filepath.Clean(path)}
	if resolved, err := realPath(d.path); err == nil {
		d.real = resolved
	}
	return d
}

// realPath resolves the symbolic links of an absolute clean path that may not exist:
// the links of the nearest existing ancestor are resolved and the missing components
// are joined to it. Any error but a missing path is returned.
func realPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	parent := filepath.Dir(path)
	if !missing(err) || parent == path {
		return "", err
	}
	resolved, err = realPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, filepath.Base(path)), nil
}

// excludes returns the --exclude options that keep the state directory and the copy of
// the source out of the copy on a local target, which rsync would find under a path of
// the source. A pattern is the name of the directory in the transfer, by its path and
// by its real path when a symbolic link leads there. An error when a path of the source
// is the directory or lies inside it, as no filter can exclude it, or when the filter
// shared by all paths would hide a directory of another path.
func (j *job) excludes() ([]string, error) {
	if j.ssh {
		return nil, nil
	}
	dirs := []directory{newDirectory("state directory", j.o.stateDir),
		newDirectory("copy of the source", j.dst)}
	operands := make([]operand, len(j.o.paths))
	for i, p := range j.o.paths {
		operands[i] = newOperand(p)
	}
	var found []exclusion
	add := func(i int, d directory, name string) {
		pattern := "--exclude=" + escapePattern(name) + "/"
		for _, e := range found {
			if e.pattern == pattern {
				return
			}
		}
		found = append(found, exclusion{pattern: pattern, name: name, dir: d, operand: i})
	}
	for i, o := range operands {
		for _, d := range dirs {
			if within(d.path, o.full) || d.real != "" && o.real != "" &&
				within(d.real, o.real) {
				return nil, fmt.Errorf("source path %q is the %s %q or inside it",
					o.raw, d.title, d.path)
			}
			if within(o.full, d.path) {
				add(i, d, o.nameOf(o.full, d.path))
			}
			if o.real != "" && d.real != "" && within(o.real, d.real) {
				add(i, d, o.nameOf(o.real, d.real))
			}
		}
	}
	if err := hidden(found, operands, dirs); err != nil {
		return nil, err
	}
	var out []string
	for _, e := range found {
		out = append(out, e.pattern)
	}
	return out, nil
}

// nameOf returns the name in the transfer of the path below the operand, root is the
// path of the operand in the same spelling.
func (o operand) nameOf(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.Join(o.name, rel)
}

// hidden returns an error when an exclusion hides an entry of another operand, of any
// type and a link with a missing target too, unless the entry leads to one of dirs, or
// when the process cannot tell whether it exists. The filter is shared, a name relative
// to a cut is the name under every operand that contains it, and rsync may see more
// than the process does: it follows links with -L and may run under sudo.
func hidden(found []exclusion, operands []operand, dirs []directory) error {
	var excluded []string
	for _, d := range dirs {
		excluded = append(excluded, d.path, d.real)
	}
	for _, e := range found {
		for i, o := range operands {
			if i == e.operand || !within(o.name, e.name) {
				continue
			}
			path := filepath.Join(o.prefix, e.name)
			_, err := os.Lstat(path)
			if err != nil {
				if missing(err) {
					continue
				}
				return unchecked(e, operands, path, o, err)
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				if !missing(err) {
					return unchecked(e, operands, path, o, err)
				}
				resolved = path
			}
			if slices.Contains(excluded, resolved) {
				continue
			}
			return fmt.Errorf("source path %q: the exclusion of the %s %q would hide "+
				"%q of the source path %q", operands[e.operand].raw, e.dir.title,
				e.dir.path, path, o.raw)
		}
	}
	return nil
}

// missing reports whether the error says that the path does not exist, which includes a
// file in the place of a directory in the middle of the path.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// unchecked returns the error for a path of another operand that the process cannot
// look at: rsync under sudo may see it and silently exclude it with the shared filter.
func unchecked(e exclusion, operands []operand, path string, o operand,
	err error) error {
	return fmt.Errorf("source path %q: cannot check whether the exclusion of the %s %q "+
		"hides %q of the source path %q: %w", operands[e.operand].raw, e.dir.title,
		e.dir.path, path, o.raw, err)
}

// within reports whether child is parent or lies below it; both paths are clean.
func within(parent, child string) bool {
	return parent == "/" || child == parent || strings.HasPrefix(child, parent+"/")
}

// escapePattern escapes the wildcards of an exclude pattern with a backslash; a name
// without them is the pattern as is, a backslash there is a letter.
func escapePattern(name string) string {
	if !strings.ContainsAny(name, "*?[") {
		return name
	}
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(name)
}

// sources returns the operands of rsync: the paths as is on a local target,
// <host>:<path> on an ssh target with an IPv6 address in brackets.
func (j *job) sources() []string {
	if !j.ssh {
		return slices.Clone(j.o.paths)
	}
	host := j.o.target.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	out := make([]string, len(j.o.paths))
	for i, p := range j.o.paths {
		out[i] = host + ":" + p
	}
	return out
}

// remoteRsync returns the value of --rsync-path, which the remote shell runs.
func (j *job) remoteRsync() string {
	program := transport.Quote(j.o.remoteProgram)
	if j.o.sudo {
		return "sudo -n " + program
	}
	return program
}

// shell returns the value of -e: the OpenSSH command with every word quoted for rsync.
func (j *job) shell() string {
	t := j.o.target
	agent := slices.Contains(t.Auth, "agent")
	words := []string{"ssh", "-F", "/dev/null"}
	if j.askpass != "" {
		// BatchMode disables the askpass program, these options keep the session
		// without prompts in its place.
		words = append(words, "-o", "PreferredAuthentications=publickey",
			"-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no")
	} else {
		words = append(words, "-o", "BatchMode=yes")
	}
	words = append(words, "-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile="+configValue(t.KnownHosts),
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "ConnectTimeout="+connectTimeout(t.ConnectTimeout),
		"-o", "ServerAliveInterval="+serverAliveInterval)
	if !agent {
		words = append(words, "-o", "IdentityAgent=none")
	}
	if j.keyFile == "" {
		// Without the option OpenSSH tries ~/.ssh/id_*, keys the target does not have.
		words = append(words, "-o", "IdentityFile=none")
	} else {
		words = append(words, "-o", "IdentityFile="+configValue(j.keyFile))
		if !agent {
			// With the option OpenSSH would not offer the keys of the agent.
			words = append(words, "-o", "IdentitiesOnly=yes")
		}
	}
	words = append(words, "-p", strconv.Itoa(t.Port), "-l", t.User)
	for i, w := range words {
		words[i] = shellWord(w)
	}
	return strings.Join(words, " ")
}

// env returns the variables of the rsync process: the askpass program and the
// passphrase it prints, nothing without a passphrase.
func (j *job) env() []string {
	if j.askpass == "" {
		return nil
	}
	return []string{"SSH_ASKPASS=" + j.askpass, "SSH_ASKPASS_REQUIRE=force",
		j.o.passphraseVar + "=" + j.passphrase}
}

// shellWord quotes one word of the -e command: rsync splits the command at spaces and
// takes text in quotes as is, a doubled quote inside the quotes is the quote itself.
func shellWord(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// configValue quotes a path for an option of OpenSSH: it reads the value of -o like a
// line of ssh_config, which splits it at spaces and expands the %-tokens.
func configValue(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// connectTimeout returns the timeout in whole seconds rounded up: ConnectTimeout=0
// would remove the limit.
func connectTimeout(d config.Duration) string {
	secs := (time.Duration(d) + time.Second - 1) / time.Second
	return strconv.FormatInt(max(int64(secs), 1), 10)
}
