package rclonefilter

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	// The tree test takes the backend memory, which registers itself in its init.
	_ "github.com/rclone/rclone/backend/all"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/filter"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/fs/walk"
)

func TestCheck(t *testing.T) {
	type args struct {
		s     Syntax
		rules []string
	}
	tests := []struct {
		name    string
		args    args
		want    []Problem
		wantErr bool
	}{
		{
			name: "form three kinds",
			args: args{s: SyntaxRclone, rules: []string{"+ a", "- b", "!"}},
		},
		{
			name: "form empty pattern",
			args: args{s: SyntaxRclone, rules: []string{"+ a", "- "}},
			want: []Problem{{Index: 1, Message: "the pattern must not be empty"}},
		},
		{
			name: "form no space",
			args: args{s: SyntaxRclone, rules: []string{"+a", "-", "+\ta"}},
			want: []Problem{
				{Index: 0, Message: "the sign must be followed by exactly one space"},
				{Index: 1, Message: "the sign must be followed by exactly one space"},
				{Index: 2, Message: "the sign must be followed by exactly one space"},
			},
		},
		{
			name: "form two spaces",
			args: args{s: SyntaxRegexp, rules: []string{"-  a", "+  "}},
			want: []Problem{
				{Index: 0, Message: "the sign must be followed by exactly one space"},
				{Index: 1, Message: "the sign must be followed by exactly one space"},
			},
		},
		{
			name: "form clear with a tail",
			args: args{s: SyntaxRclone, rules: []string{"! x", "!!", "!"}},
			want: []Problem{
				{Index: 0, Message: `"!" must have nothing after it`},
				{Index: 1, Message: `"!" must have nothing after it`},
			},
		},
		{
			name: "form no sign",
			args: args{s: SyntaxRegexp, rules: []string{"", "a", "* a", "# a"}},
			want: []Problem{
				{Index: 0, Message: `must be "+ <pattern>", "- <pattern>" or "!"`},
				{Index: 1, Message: `must be "+ <pattern>", "- <pattern>" or "!"`},
				{Index: 2, Message: `must be "+ <pattern>", "- <pattern>" or "!"`},
				{Index: 3, Message: `must be "+ <pattern>", "- <pattern>" or "!"`},
			},
		},
		{
			name: "rclone valid",
			args: args{s: SyntaxRclone, rules: []string{
				"+ /releases/**", "- *.tmp", `- {{\d+}}`, "- dir/",
			}},
		},
		{
			name: "rclone bad glob",
			args: args{s: SyntaxRclone, rules: []string{"- ["}},
			want: []Problem{{Index: 0, Message: `mismatched '[' and ']' in glob "["`}},
		},
		{
			name: "rclone bad glob ending in slash",
			args: args{s: SyntaxRclone, rules: []string{"- [/"}},
			want: []Problem{{Index: 0, Message: `mismatched '[' and ']' in glob "[/"`}},
		},
		{
			name: "rclone bad range without braces",
			args: args{s: SyntaxRclone, rules: []string{"- x[z-a]"}},
			want: []Problem{{Index: 0, Message: `bad glob pattern "x[z-a]" ` +
				`(regexp "(^|/)x[z-a]$"): error parsing regexp: ` +
				"invalid character class range: `z-a`"}},
		},
		{
			name: "rclone bad range beside braces",
			args: args{s: SyntaxRclone, rules: []string{`- x[z-a]{{\d}}`}},
			want: []Problem{{Index: 0, Message: `bad glob pattern "x[z-a]{{\\d}}" ` +
				`(regexp "(^|/)x[z-a](\\d)$"): error parsing regexp: ` +
				"invalid character class range: `z-a`"}},
		},
		{
			name: "rclone bad range before bad braces",
			args: args{s: SyntaxRclone, rules: []string{"- x[z-a]{{(}}"}},
			want: []Problem{{Index: 0, Message: `bad glob pattern "x[z-a]{{(}}" ` +
				`(regexp "(^|/)x[z-a](()$"): error parsing regexp: ` +
				"invalid character class range: `z-a`"}},
		},
		{
			name: "rclone same bad range in braces and beside",
			args: args{s: SyntaxRclone, rules: []string{"- x[z-a]{{[z-a]}}"}},
			want: []Problem{{Index: 0, Message: `bad glob pattern "x[z-a]{{[z-a]}}" ` +
				`(regexp "(^|/)x[z-a]([z-a])$"): error parsing regexp: ` +
				"invalid character class range: `z-a`"}},
		},
		{
			name: "rclone two bad braces",
			args: args{s: SyntaxRclone, rules: []string{"- {{(}}{{[z-a]}}"}},
			want: []Problem{{
				Index: 0, Message: "invalid regexp in {{}}: invalid character class range",
			}},
		},
		{
			name: "rclone braces closing each other",
			args: args{s: SyntaxRclone, rules: []string{"- {{a(}}{{b)}}"}},
			want: []Problem{{Index: 0, Message: "invalid regexp in {{}}: missing closing )"}},
		},
		{
			name: "rclone backslash before end of braces",
			args: args{s: SyntaxRclone, rules: []string{`- {{a\}}`}},
			want: []Problem{{Index: 0, Message: `bad glob pattern "{{a\\}}" ` +
				`(regexp "(^|/)(a\\)$"): error parsing regexp: missing closing ): ` +
				"`(^|/)(a\\)$`"}},
		},
		{
			name: "rclone bad braces after escaped brace in group",
			args: args{s: SyntaxRclone, rules: []string{`- {x\{{(}}`}},
			want: []Problem{{Index: 0, Message: "invalid regexp in {{}}: missing closing )"}},
		},
		{
			name: "rclone bad regexp in second braces",
			args: args{s: SyntaxRclone, rules: []string{`- [{{]{{\d}}b{{a}}}c{{(}}`}},
			want: []Problem{{Index: 0, Message: "invalid regexp in {{}}: missing closing )"}},
		},
		{
			name: "rclone bad regexp in braces",
			args: args{s: SyntaxRclone, rules: []string{"- {{(}}"}},
			want: []Problem{{Index: 0, Message: "invalid regexp in {{}}: missing closing )"}},
		},
		{
			name: "rclone bad rule of directories",
			args: args{s: SyntaxRclone, rules: []string{"- a[/]b", "+ a[/]b"}},
			want: []Problem{{Index: 1, Message: `mismatched '[' and ']' in glob "a[/"`}},
		},
		{
			name: "regexp valid",
			args: args{s: SyntaxRegexp, rules: []string{
				"- ^releases/", `- \.tmp$`, "- /cache/", "+ a}}", `- \**`, `- \Q}}\E`, "!",
				"+ a|b",
			}},
		},
		{
			name: "regexp bad expression",
			args: args{s: SyntaxRegexp, rules: []string{"+ a", "- a)(b"}},
			want: []Problem{{Index: 1, Message: "error parsing regexp: unexpected ): `a)(b`"}},
		},
		{
			name:    "unknown syntax",
			args:    args{s: Syntax("glob"), rules: []string{"+ a"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Check(tt.args.s, tt.args.rules)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Check() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Check() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestNew(t *testing.T) {
	saved := filter.Opt
	t.Cleanup(func() { filter.Opt = saved })
	filter.Opt = filter.Options{
		DeleteExcluded: true,
		MinAge:         fs.Duration(time.Hour),
		MaxAge:         fs.Duration(2 * time.Hour),
		MinSize:        1,
		MaxSize:        2,
		RulesOpt:       filter.RulesOpt{ExcludeRule: []string{"*"}},
	}
	type args struct {
		s     Syntax
		rules []string
		opts  []Option
	}
	tests := []struct {
		name               string
		args               args
		wantDeleteExcluded bool
		wantErr            string
	}{
		{
			name: "no rules",
			args: args{s: SyntaxRclone},
		},
		{
			name: "delete excluded",
			args: args{
				s: SyntaxRegexp, rules: []string{`- \.tmp$`},
				opts: []Option{WithDeleteExcluded(true)},
			},
			wantDeleteExcluded: true,
		},
		{
			name: "delete excluded off",
			args: args{
				s: SyntaxRclone, rules: []string{"- *.tmp"},
				opts: []Option{WithDeleteExcluded(true), WithDeleteExcluded(false)},
			},
		},
		{
			name:    "problem",
			args:    args{s: SyntaxRegexp, rules: []string{"+ a", "- "}},
			wantErr: "filter rule 1: the pattern must not be empty",
		},
		{
			name: "first of several problems",
			args: args{
				s: SyntaxRegexp, rules: []string{"+ a", "-", "- a)(b", "- ", "! x"},
			},
			wantErr: "filter rule 1: the sign must be followed by exactly one space",
		},
		{
			name:    "unknown syntax",
			args:    args{s: Syntax("glob")},
			wantErr: `unknown filter syntax "glob"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := New(tt.args.s, tt.args.rules, tt.args.opts...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("New() error = %v, want %q", err, tt.wantErr)
				}
				if got != nil {
					t.Errorf("New() = %v, want nil", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			if got.Opt.DeleteExcluded != tt.wantDeleteExcluded {
				t.Errorf("New().Opt.DeleteExcluded = %v, want %v",
					got.Opt.DeleteExcluded, tt.wantDeleteExcluded)
			}
			if got.Opt.MinAge != fs.DurationOff || got.Opt.MaxAge != fs.DurationOff ||
				got.Opt.MinSize != -1 || got.Opt.MaxSize != -1 {
				t.Errorf("New().Opt = %+v, want the defaults of rclone", got.Opt)
			}
			if len(got.Opt.ExcludeRule) != 0 {
				t.Errorf("New().Opt.ExcludeRule = %q, want none", got.Opt.ExcludeRule)
			}
			if tt.args.s == SyntaxRegexp && got.UsesDirectoryFilters() {
				t.Error("New().UsesDirectoryFilters() = true, want false")
			}
			if got.InActive() != (len(tt.args.rules) == 0) {
				t.Errorf("New().InActive() = %v, want %v", got.InActive(),
					len(tt.args.rules) == 0)
			}
		})
	}
}

// treeFiles are the files of the tree of TestNew_tree in the order of slices.Sort.
var treeFiles = []string{
	"a.tmp/inner.txt",
	"brace/a}}b",
	"cache/root.txt",
	"docs/draft.tmp",
	"docs/readme.md",
	"line\nreleases/z.txt",
	"logs/2024/app.log",
	"nums/123",
	"nums/a1",
	"releases/notes.tmp",
	"releases/v1/app.tar",
	"star/a**b",
	"x/cache/deep/a.txt",
	"x/cache/old.bin",
	"x/releases/keep.txt",
	"z\ny.tmp",
}

// treeDirs are the directories of the tree of TestNew_tree in the order of slices.Sort.
var treeDirs = []string{
	"a.tmp",
	"brace",
	"cache",
	"docs",
	"line\nreleases",
	"logs",
	"logs/2024",
	"nums",
	"releases",
	"releases/v1",
	"star",
	"x",
	"x/cache",
	"x/cache/deep",
	"x/releases",
}

func TestNew_tree(t *testing.T) {
	root := newTree(t)
	type args struct {
		s     Syntax
		rules []string
	}
	tests := []struct {
		name string
		args args
		// excluded are the files of treeFiles the filter does not take.
		excluded []string
	}{
		{
			name: "rclone no rules",
			args: args{s: SyntaxRclone},
		},
		{
			name:     "rclone releases only",
			args:     args{s: SyntaxRclone, rules: []string{"+ /releases/**", "- *"}},
			excluded: slices.DeleteFunc(slices.Clone(treeFiles), hasPrefix("releases/")),
		},
		{
			name:     "rclone tmp",
			args:     args{s: SyntaxRclone, rules: []string{"- *.tmp"}},
			excluded: []string{"docs/draft.tmp", "releases/notes.tmp", "z\ny.tmp"},
		},
		{
			name:     "rclone regexp in braces",
			args:     args{s: SyntaxRclone, rules: []string{`- {{\d+}}`}},
			excluded: []string{"nums/123"},
		},
		{
			name: "regexp no rules",
			args: args{s: SyntaxRegexp},
		},
		{
			name:     "regexp start of the path",
			args:     args{s: SyntaxRegexp, rules: []string{"- ^releases/"}},
			excluded: []string{"releases/notes.tmp", "releases/v1/app.tar"},
		},
		{
			name:     "regexp end of the path",
			args:     args{s: SyntaxRegexp, rules: []string{`- \.tmp$`}},
			excluded: []string{"docs/draft.tmp", "releases/notes.tmp", "z\ny.tmp"},
		},
		{
			name:     "regexp anywhere",
			args:     args{s: SyntaxRegexp, rules: []string{"- /cache/"}},
			excluded: []string{"x/cache/deep/a.txt", "x/cache/old.bin"},
		},
		{
			name:     "regexp first match",
			args:     args{s: SyntaxRegexp, rules: []string{`+ \.tmp$`, "- ^releases/"}},
			excluded: []string{"releases/v1/app.tar"},
		},
		{
			name:     "regexp clear",
			args:     args{s: SyntaxRegexp, rules: []string{`- \.tmp$`, "!", "- ^docs/"}},
			excluded: []string{"docs/draft.tmp", "docs/readme.md"},
		},
		{
			name:     "regexp include and exclude all",
			args:     args{s: SyntaxRegexp, rules: []string{"+ ^docs/", "- ."}},
			excluded: slices.DeleteFunc(slices.Clone(treeFiles), hasPrefix("docs/")),
		},
		{
			name:     "regexp alternation",
			args:     args{s: SyntaxRegexp, rules: []string{`- ^docs/|\.log$`}},
			excluded: []string{"docs/draft.tmp", "docs/readme.md", "logs/2024/app.log"},
		},
		{
			name:     "regexp stars",
			args:     args{s: SyntaxRegexp, rules: []string{`- \**`}},
			excluded: treeFiles,
		},
		{
			name:     "regexp quoted stars",
			args:     args{s: SyntaxRegexp, rules: []string{`- \Q**\E`}},
			excluded: []string{"star/a**b"},
		},
		{
			name:     "regexp braces",
			args:     args{s: SyntaxRegexp, rules: []string{"- a}}"}},
			excluded: []string{"brace/a}}b"},
		},
		{
			name: "regexp dot without newline",
			args: args{s: SyntaxRegexp, rules: []string{"- z.y"}},
		},
		{
			name:     "regexp dot with newline",
			args:     args{s: SyntaxRegexp, rules: []string{"- (?s)z.y"}},
			excluded: []string{"z\ny.tmp"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := New(tt.args.s, tt.args.rules)
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			files, dirs, err := walkTree(root, f)
			if err != nil {
				t.Fatalf("walk.Walk() error = %v", err)
			}
			want := slices.DeleteFunc(slices.Clone(treeFiles), func(name string) bool {
				return slices.Contains(tt.excluded, name)
			})
			if !slices.Equal(files, want) {
				t.Errorf("files = %q, want %q", files, want)
			}
			if tt.args.s == SyntaxRegexp && !slices.Equal(dirs, treeDirs) {
				t.Errorf("directories = %q, want all of %q", dirs, treeDirs)
			}
			if tt.args.s == SyntaxRegexp && f.UsesDirectoryFilters() {
				t.Error("UsesDirectoryFilters() = true, want false")
			}
		})
	}
}

// hasPrefix returns the function for slices.DeleteFunc that deletes the names with the
// prefix.
func hasPrefix(prefix string) func(string) bool {
	return func(name string) bool { return strings.HasPrefix(name, prefix) }
}

// walkContext returns the context with its own options of rclone: RCLONE_* variables set
// the global ones, and the walk reads fast_list and no_traverse from them.
func walkContext() context.Context {
	ctx, ci := fs.AddConfig(context.Background())
	ci.UseListR = false
	ci.NoTraverse = false
	return ctx
}

// newTree puts treeFiles into the bucket of the backend memory and returns its root. It
// calls Put directly: dry-run, limits and the accounting of rclone must not touch it.
func newTree(t *testing.T) fs.Fs {
	t.Helper()
	ctx := context.Background()
	root, err := fs.NewFs(ctx, ":memory:rclonefilter-tree")
	if err != nil {
		t.Fatalf("fs.NewFs() error = %v", err)
	}
	for _, name := range treeFiles {
		info := object.NewStaticObjectInfo(name, time.Now(), int64(len(name)), true, nil, nil)
		if _, err := root.Put(ctx, bytes.NewReader([]byte(name)), info); err != nil {
			t.Fatalf("Put(%q) error = %v", name, err)
		}
	}
	return root
}

// walkTree walks root with the filter f and returns the sorted paths of the files and of
// the directories the walk takes.
func walkTree(root fs.Fs, f *filter.Filter) (files, dirs []string, err error) {
	ctx := filter.ReplaceConfig(walkContext(), f)
	err = walk.Walk(ctx, root, "", false, -1,
		func(_ string, entries fs.DirEntries, err error) error {
			if err != nil {
				return err
			}
			for _, entry := range entries {
				switch entry := entry.(type) {
				case fs.Object:
					files = append(files, entry.Remote())
				case fs.Directory:
					dirs = append(dirs, entry.Remote())
				}
			}
			return nil
		})
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(files)
	slices.Sort(dirs)
	return files, dirs, nil
}
