// cspell:ignore dumpall pgbasebackup pgdump pgdumpall rclone xtrabackup

package artifact

import (
	"io/fs"
	"reflect"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/config"
	"github.com/megalomania428/mega-doub/pkg/source/files"
	"github.com/megalomania428/mega-doub/pkg/source/mysqldump"
	"github.com/megalomania428/mega-doub/pkg/source/pgbasebackup"
	"github.com/megalomania428/mega-doub/pkg/source/pgdump"
	"github.com/megalomania428/mega-doub/pkg/source/pgdumpall"
	"github.com/megalomania428/mega-doub/pkg/source/xtrabackup"
)

// at returns the time of the minute m of a fixed day.
func at(m int) time.Time {
	return time.Date(2026, 12, 22, 10, m, 0, 0, time.UTC)
}

// file returns a regular file of a revision.
func file(p string, size int64, m int) File {
	return File{Path: p, Size: size, ModTime: at(m), Mode: 0o600}
}

// dir returns a directory of a revision, its path ends with "/".
func dir(p string, m int) File {
	return File{Path: p + "/", ModTime: at(m), Mode: fs.ModeDir | 0o700}
}

// typesOf returns the SourceTypes of m, keyed by "<target>/<source>".
func typesOf(m map[string]string) SourceTypes {
	return func(target, source string) string {
		return m[target+"/"+source]
	}
}

// testSource is a source configuration for ConfigTypes.
type testSource struct {
	config.SourceBase
}

// Validate finds no problem.
func (testSource) Validate() []config.Problem {
	return nil
}

func TestBuiltinLayouts(t *testing.T) {
	builtin := []string{files.Type, pgdump.Type, pgdumpall.Type, pgbasebackup.Type, "rclone",
		mysqldump.TypeMySQL, mysqldump.TypeMariaDB, xtrabackup.TypeMySQL,
		xtrabackup.TypeMariaDB}
	for _, typ := range builtin {
		if layoutOf(typ) == nil {
			t.Errorf("layoutOf(%q) = nil, want the built-in layout", typ)
		}
	}
}

func TestConfigTypes(t *testing.T) {
	cfg := &config.Config{Targets: []config.Target{
		{
			TargetSettings: config.TargetSettings{Name: "h1"},
			Sources: []config.SourceConfig{
				testSource{config.SourceBase{Type: "pg_dump", ID: "db"}},
				testSource{config.SourceBase{Type: "files", ID: "etc"}},
			},
		},
		{
			TargetSettings: config.TargetSettings{Name: "h2"},
			Sources: []config.SourceConfig{
				testSource{config.SourceBase{Type: "rclone", ID: "db"}},
			},
		},
	}}
	type args struct {
		target string
		source string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{name: "first target", args: args{target: "h1", source: "db"}, want: "pg_dump"},
		{name: "second source", args: args{target: "h1", source: "etc"}, want: "files"},
		{name: "id of another target", args: args{target: "h2", source: "db"}, want: "rclone"},
		{name: "unknown source", args: args{target: "h2", source: "etc"}, want: ""},
		{name: "unknown target", args: args{target: "h3", source: "db"}, want: ""},
	}
	types := ConfigTypes(cfg)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := types(tt.args.target, tt.args.source); got != tt.want {
				t.Errorf("ConfigTypes()() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestArtifacts(t *testing.T) {
	types := typesOf(map[string]string{
		"h1/etc": "files", "h1/db": "pg_dump", "h1/all": "pg_dumpall",
		"h1/bb": "pg_basebackup", "h2/bb": "pg_basebackup", "h2/web": "rclone",
	})
	type args struct {
		files []File
		types SourceTypes
	}
	tests := []struct {
		name string
		args args
		want []Artifact
	}{
		{
			name: "tree of files",
			args: args{types: types, files: []File{
				dir("h1/etc", 1), file("h1/etc/a.conf", 3, 2), dir("h1/etc/sub", 3),
				file("h1/etc/sub/b.sql", 4, 4),
			}},
			want: []Artifact{{
				Target: "h1", Source: "etc", Path: "h1/etc", Kind: KindTree, Size: 7, ModTime: at(4),
				Files: []File{
					dir("h1/etc", 1), file("h1/etc/a.conf", 3, 2), dir("h1/etc/sub", 3),
					file("h1/etc/sub/b.sql", 4, 4),
				},
			}},
		},
		{
			name: "empty tree of rclone",
			args: args{types: types, files: []File{dir("h2/web", 5)}},
			want: []Artifact{{
				Target: "h2", Source: "web", Path: "h2/web", Kind: KindTree, ModTime: at(5),
				Files: []File{dir("h2/web", 5)},
			}},
		},
		{
			name: "pg_dump",
			args: args{types: types, files: []File{
				dir("h1/db", 1), file("h1/db/_globals.sql", 2, 2), file("h1/db/app.dump", 10, 3),
				file("h1/db/old.sql", 5, 1), file("h1/db/x.tar", 6, 1), dir("h1/db/y.dir", 4),
				file("h1/db/y.dir/toc.dat", 7, 4), file("h1/db/app.dump.part", 1, 5),
				dir("h1/db/z.dir.part", 5), file("h1/db/z.dir.part/toc.dat", 8, 5),
			}},
			want: []Artifact{
				{
					Target: "h1", Source: "db", Path: "h1/db/_globals.sql", Kind: KindCluster, Size: 2,
					ModTime: at(2), Files: []File{file("h1/db/_globals.sql", 2, 2)},
				},
				{
					Target: "h1", Source: "db", Path: "h1/db/app.dump", Kind: KindCustom, Size: 10,
					ModTime: at(3), Files: []File{file("h1/db/app.dump", 10, 3)},
				},
				{
					Target: "h1", Source: "db", Path: "h1/db/app.dump.part", Kind: KindUnknown, Size: 1,
					ModTime: at(5), Files: []File{file("h1/db/app.dump.part", 1, 5)},
				},
				{
					Target: "h1", Source: "db", Path: "h1/db/old.sql", Kind: KindPlain, Size: 5,
					ModTime: at(1), Files: []File{file("h1/db/old.sql", 5, 1)},
				},
				{
					Target: "h1", Source: "db", Path: "h1/db/x.tar", Kind: KindTar, Size: 6,
					ModTime: at(1), Files: []File{file("h1/db/x.tar", 6, 1)},
				},
				{
					Target: "h1", Source: "db", Path: "h1/db/y.dir", Kind: KindTree, Size: 7,
					ModTime: at(4),
					Files:   []File{dir("h1/db/y.dir", 4), file("h1/db/y.dir/toc.dat", 7, 4)},
				},
				{
					Target: "h1", Source: "db", Path: "h1/db/z.dir.part/toc.dat",
					Kind: KindUnknown, Size: 8,
					ModTime: at(5), Files: []File{file("h1/db/z.dir.part/toc.dat", 8, 5)},
				},
			},
		},
		{
			name: "pg_dumpall",
			args: args{types: types, files: []File{
				dir("h1/all", 1), file("h1/all/cluster.sql", 9, 2),
			}},
			want: []Artifact{{
				Target: "h1", Source: "all", Path: "h1/all/cluster.sql", Kind: KindCluster, Size: 9,
				ModTime: at(2), Files: []File{file("h1/all/cluster.sql", 9, 2)},
			}},
		},
		{
			name: "pg_basebackup",
			args: args{types: types, files: []File{
				dir("h1/bb", 1), file("h1/bb/base.tar", 20, 2),
				dir("h2/bb", 1), dir("h2/bb/basebackup", 3), file("h2/bb/basebackup/base.tar", 20, 3),
				file("h2/bb/basebackup/pg_wal.tar", 5, 3),
				file("h2/bb/basebackup/backup_manifest", 2, 4),
			}},
			want: []Artifact{
				{
					Target: "h1", Source: "bb", Path: "h1/bb/base.tar", Kind: KindTar, Size: 20,
					ModTime: at(2), Files: []File{file("h1/bb/base.tar", 20, 2)},
				},
				{
					Target: "h2", Source: "bb", Path: "h2/bb/basebackup", Kind: KindTree, Size: 2,
					ModTime: at(4), Files: []File{
						dir("h2/bb/basebackup", 3), file("h2/bb/basebackup/backup_manifest", 2, 4),
					},
				},
				{
					Target: "h2", Source: "bb", Path: "h2/bb/basebackup/base.tar",
					Kind: KindTar, Size: 20,
					ModTime: at(3), Files: []File{file("h2/bb/basebackup/base.tar", 20, 3)},
				},
				{
					Target: "h2", Source: "bb", Path: "h2/bb/basebackup/pg_wal.tar",
					Kind: KindTar, Size: 5,
					ModTime: at(3), Files: []File{file("h2/bb/basebackup/pg_wal.tar", 5, 3)},
				},
			},
		},
		{
			name: "unknown sources and loose files",
			args: args{types: types, files: []File{
				dir("h3", 1), dir("h3/gone", 1), file("h3/gone/a.dump", 4, 2), file("h3/loose", 1, 3),
				file("top", 2, 4),
			}},
			want: []Artifact{
				{
					Target: "h3", Source: "gone", Path: "h3/gone/a.dump", Kind: KindUnknown, Size: 4,
					ModTime: at(2), Files: []File{file("h3/gone/a.dump", 4, 2)},
				},
				{
					Target: "h3", Path: "h3/loose", Kind: KindUnknown, Size: 1,
					ModTime: at(3), Files: []File{file("h3/loose", 1, 3)},
				},
				{
					Target: "top", Path: "top", Kind: KindUnknown, Size: 2,
					ModTime: at(4), Files: []File{file("top", 2, 4)},
				},
			},
		},
		{
			name: "nil types",
			args: args{files: []File{dir("h1/etc", 1), file("h1/etc/a", 1, 2)}},
			want: []Artifact{{
				Target: "h1", Source: "etc", Path: "h1/etc/a", Kind: KindUnknown, Size: 1,
				ModTime: at(2), Files: []File{file("h1/etc/a", 1, 2)},
			}},
		},
		{name: "no files", args: args{types: types}, want: []Artifact{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Artifacts(tt.args.files, tt.args.types); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Artifacts() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestFresh(t *testing.T) {
	types := typesOf(map[string]string{"h1/db": "pg_dump", "h1/etc": "files"})
	type args struct {
		files []File
		types SourceTypes
	}
	tests := []struct {
		name string
		args args
		want []string // Path of each artifact
	}{
		{
			name: "newest of each kind",
			args: args{types: types, files: []File{
				file("h1/db/a.dump", 1, 3), file("h1/db/b.dump", 1, 5), file("h1/db/c.dump", 1, 4),
				file("h1/db/_globals.sql", 1, 1), file("h1/db/a.sql", 1, 2),
				dir("h1/etc", 1), file("h1/etc/f", 1, 9),
			}},
			want: []string{"h1/db/_globals.sql", "h1/db/b.dump", "h1/db/a.sql", "h1/etc"},
		},
		{
			name: "smaller path on a tie",
			args: args{types: types, files: []File{
				file("h1/db/b.dump", 1, 3), file("h1/db/a.dump", 1, 3),
			}},
			want: []string{"h1/db/a.dump"},
		},
		{
			name: "sources and targets apart",
			args: args{types: types, files: []File{
				file("h2/db/x", 1, 1), file("h1/db/a.dump", 1, 1), file("h1/zz/y", 1, 1),
			}},
			want: []string{"h1/db/a.dump", "h1/zz/y", "h2/db/x"},
		},
		{
			name: "one source id in two targets",
			args: args{
				types: typesOf(map[string]string{"h1/db": "pg_dump", "h2/db": "pg_dump"}),
				files: []File{file("h2/db/b.dump", 1, 1), file("h1/db/a.dump", 1, 2)},
			},
			want: []string{"h1/db/a.dump", "h2/db/b.dump"},
		},
		{name: "no files", args: args{types: types}, want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, a := range Fresh(tt.args.files, tt.args.types) {
				got = append(got, a.Path)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Fresh() = %v, want %v", got, tt.want)
			}
		})
	}
}
