// cspell:ignore Ehidden Epart EPART Fglobals база

package dump

import (
	"path/filepath"
	"testing"
)

func TestFileName(t *testing.T) {
	type args struct {
		item string
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		{name: "plain", args: args{item: "app-db_1.v2"}, want: "app-db_1.v2"},
		{name: "space", args: args{item: "my db"}, want: "my%20db"},
		{name: "slash", args: args{item: "a/b"}, want: "a%2Fb"},
		{name: "unicode", args: args{item: "база"}, want: "%D0%B1%D0%B0%D0%B7%D0%B0"},
		{name: "percent", args: args{item: "50%"}, want: "50%25"},
		{name: "dot dot", args: args{item: ".."}, want: "%2E%2E"},
		{name: "leading dot", args: args{item: ".hidden"}, want: "%2Ehidden"},
		{name: "leading underscore", args: args{item: "_globals"}, want: "%5Fglobals"},
		{name: "inner underscore and dot", args: args{item: "a_b.c"}, want: "a_b.c"},
		{name: "trailing dot", args: args{item: "a."}, want: "a%2E"},
		{name: "part", args: args{item: "foo.part"}, want: "foo%2Epart"},
		{name: "part in upper case", args: args{item: "FOO.PART"}, want: "FOO%2EPART"},
		{name: "part before the end", args: args{item: "foo.part.x"}, want: "foo.part.x"},
		{name: "empty", args: args{item: ""}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FileName(tt.args.item)
			if (err != nil) != tt.wantErr {
				t.Errorf("FileName() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("FileName() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestItemName(t *testing.T) {
	type args struct {
		name string
	}
	tests := []struct {
		name  string
		args  args
		want  string
		want1 bool
	}{
		{name: "plain", args: args{name: "app"}, want: "app", want1: true},
		{name: "codes", args: args{name: "my%20db%2Fx"}, want: "my db/x", want1: true},
		{name: "trailing dot", args: args{name: "a%2E"}, want: "a.", want1: true},
		{name: "needless code", args: args{name: "%61pp"}},
		{name: "lower case code", args: args{name: "my%2fdb"}},
		{name: "short code", args: args{name: "db%2"}},
		{name: "raw space", args: args{name: "my db"}},
		{name: "leading underscore", args: args{name: "_globals"}},
		{name: "leading dot", args: args{name: ".app.old"}},
		{name: "empty", args: args{name: ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, got1 := ItemName(tt.args.name)
			if got != tt.want {
				t.Errorf("ItemName() got = %v, want %v", got, tt.want)
			}
			if got1 != tt.want1 {
				t.Errorf("ItemName() got1 = %v, want %v", got1, tt.want1)
			}
		})
	}
}

// TestFileName_reversible checks on a set of names that FileName is reversible, gives
// no equal names and gives names that Create takes.
func TestFileName_reversible(t *testing.T) {
	items := []string{"a", "A", "a.", "a..", ".", "..", "_", "_a", "%5Fa", "a b", "a/b",
		"a%2Fb", "a%", "foo.part", "foo.Part", "foo%2Epart", "x.old", ".x.old", "база",
		"a\nb", "a\x00b", "-a", "a-", "a.part.", "...", " ", "a.sql"}
	seen := make(map[string]string, len(items))
	for _, item := range items {
		name, err := FileName(item)
		if err != nil {
			t.Fatalf("FileName(%q) error = %v", item, err)
		}
		if other, ok := seen[name]; ok {
			t.Errorf("FileName(%q) = FileName(%q) = %q", item, other, name)
		}
		seen[name] = item
		if got, ok := ItemName(name); !ok || got != item {
			t.Errorf("ItemName(%q) = %q, %v, want %q, true", name, got, ok, item)
		}
		if reserved(name) {
			t.Errorf("FileName(%q) = %q, a reserved name", item, name)
		}
	}
}

func TestPath(t *testing.T) {
	type args struct {
		dir  string
		item string
		form Form
	}
	dir := t.TempDir()
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		{name: "file", args: args{dir: dir, item: "my db", form: Form{Suffix: ".sql"}},
			want: filepath.Join(dir, "my%20db.sql")},
		{name: "directory", args: args{dir: dir, item: "a.", form: Form{Dir: true}},
			want: filepath.Join(dir, "a%2E")},
		{name: "empty item", args: args{dir: dir, form: Form{Suffix: ".sql"}},
			wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Path(tt.args.dir, tt.args.item, tt.args.form)
			if (err != nil) != tt.wantErr {
				t.Errorf("Path() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("Path() = %v, want %v", got, tt.want)
			}
		})
	}
}
