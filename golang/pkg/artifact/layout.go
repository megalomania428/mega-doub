// cspell:ignore basebackup dumpall rclone

// Package artifact is documented in artifact.go.
package artifact

import (
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
)

// File is one entry of a revision.
type File struct {
	// Path is relative to the root of the copy with "/" as the separator; the path of a
	// directory may end with "/".
	Path    string
	Size    int64
	ModTime time.Time
	Mode    fs.FileMode
}

// Artifact is one artifact of a revision: a file or a tree of files.
type Artifact struct {
	Target string
	Source string
	// Path is relative to the root of the copy, without a trailing "/".
	Path string
	Kind string
	// Size is the sum of the sizes of the files of the artifact except directories.
	Size int64
	// ModTime is the latest time of the entries of the artifact.
	ModTime time.Time
	// Files are the entries of the artifact in the order of the revision. A tree holds
	// the entries under Path except those of other artifacts nested in it.
	Files []File
}

// SourceTypes returns the type of the source with the identifier source of the target
// with the name target, "" for a source that it does not know.
type SourceTypes func(target, source string) string

// ConfigTypes returns the SourceTypes of the targets and sources of cfg.
func ConfigTypes(cfg *config.Config) SourceTypes {
	types := map[[2]string]string{}
	for _, t := range cfg.Targets {
		for _, s := range t.Sources {
			if s != nil {
				types[[2]string{t.Name, s.SourceID()}] = s.SourceType()
			}
		}
	}
	return func(target, source string) string {
		return types[[2]string{target, source}]
	}
}

// Artifacts groups files into artifacts by the layouts of the types of their sources
// and returns them sorted by Path. The directory of a source is
// <target>/<source> under the root of the copy. A file that no layout knows, a file of a
// source of an unknown type and a file outside the directory of a source is an
// artifact of KindUnknown on its own; such directories are not artifacts. A nil types
// knows no source.
func Artifacts(files []File, types SourceTypes) []Artifact {
	byPath := map[string]*Artifact{}
	var order []string
	for _, f := range files {
		target, source, root, kind, ok := place(f, types)
		if !ok {
			continue
		}
		p := path.Join(target, source, root)
		a := byPath[p]
		if a == nil {
			a = &Artifact{Target: target, Source: source, Path: p, Kind: kind}
			byPath[p] = a
			order = append(order, p)
		}
		if !isDir(f) {
			a.Size += f.Size
		}
		if f.ModTime.After(a.ModTime) {
			a.ModTime = f.ModTime
		}
		a.Files = append(a.Files, f)
	}
	sort.Strings(order)
	out := make([]Artifact, 0, len(order))
	for _, p := range order {
		out = append(out, *byPath[p])
	}
	return out
}

// Fresh returns, for each source and kind, the artifact of Artifacts with the latest
// ModTime, the smaller Path on a tie, sorted by Target, Source and Kind.
func Fresh(files []File, types SourceTypes) []Artifact {
	type key struct{ target, source, kind string }
	best := map[key]Artifact{}
	for _, a := range Artifacts(files, types) {
		k := key{a.Target, a.Source, a.Kind}
		b, ok := best[k]
		if !ok || a.ModTime.After(b.ModTime) ||
			(a.ModTime.Equal(b.ModTime) && a.Path < b.Path) {
			best[k] = a
		}
	}
	out := make([]Artifact, 0, len(best))
	for _, a := range best {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Kind < b.Kind
	})
	return out
}

// place returns the target, the source, the root of the artifact relative to the
// directory of the source and the kind of the artifact of f; ok is false for an entry
// that belongs to no artifact.
func place(f File, types SourceTypes) (target, source, root, kind string, ok bool) {
	dir := isDir(f)
	p := strings.TrimSuffix(f.Path, "/")
	parts := strings.SplitN(p, "/", 3)
	rel := ""
	switch {
	case len(parts) == 3:
		rel = parts[2]
	case len(parts) == 2 && dir:
	default:
		// A file outside the directory of a source or the copy root itself.
		if dir {
			return "", "", "", "", false
		}
		return parts[0], "", strings.Join(parts[1:], "/"), KindUnknown, true
	}
	target, source = parts[0], parts[1]
	if types != nil {
		if l := layoutOf(types(target, source)); l != nil {
			root, kind = l(rel, dir)
		}
	}
	if kind == "" {
		if dir {
			return "", "", "", "", false
		}
		root, kind = rel, KindUnknown
	}
	return target, source, root, kind, true
}

// isDir tells whether f is a directory.
func isDir(f File) bool {
	return f.Mode.IsDir() || strings.HasSuffix(f.Path, "/")
}

// treeLayout is the layout of a source whose whole directory is one tree.
func treeLayout(string, bool) (string, string) {
	return "", KindTree
}

// pgDumpLayout is the layout of the source pg_dump: <db>.sql, <db>.dump, <db>.tar,
// the unpacked tar <db>.dir and the globals _globals.sql. The name of a database never
// starts with "_", the encoding of names escapes it.
func pgDumpLayout(rel string, dir bool) (string, string) {
	first, _, nested := strings.Cut(rel, "/")
	if nested || dir {
		if strings.HasSuffix(first, ".dir") {
			return first, KindTree
		}
		return "", ""
	}
	switch {
	case rel == "_globals.sql":
		return rel, KindCluster
	case strings.HasSuffix(rel, ".sql"):
		return rel, KindPlain
	case strings.HasSuffix(rel, ".dump"):
		return rel, KindCustom
	case strings.HasSuffix(rel, ".tar"):
		return rel, KindTar
	}
	return "", ""
}

// pgDumpAllLayout is the layout of the source pg_dumpall: cluster.sql.
func pgDumpAllLayout(rel string, dir bool) (string, string) {
	if rel == "cluster.sql" && !dir {
		return rel, KindCluster
	}
	return "", ""
}

// pgBaseBackupLayout is the layout of the source pg_basebackup: base.tar or the tree
// base on the side of the data, the tree basebackup with the archives in it locally.
func pgBaseBackupLayout(rel string, dir bool) (string, string) {
	first, rest, nested := strings.Cut(rel, "/")
	switch {
	case rel == "base.tar" && !dir:
		return rel, KindTar
	case first == "base" && (nested || dir):
		return first, KindTree
	case first == "basebackup" && (nested || dir):
		if !dir && !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".tar") {
			return rel, KindTar
		}
		return first, KindTree
	}
	return "", ""
}
