//go:build integration && linux

package integration

// cspell:ignore doub rclone rustfs sftp sshd xbin

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rclone/rclone/fs/config/obscure"
)

// TestRclone backs up rclone sources into a local storage and restores the revisions
// with the patched CLI. The remotes are the rustfs of scripts/tests/integration.sh and
// the sshd of the test.
func TestRclone(t *testing.T) {
	s := newRcloneSuite(t)
	t.Run("s3", s.testS3)
	t.Run("filters", s.testFilters)
	t.Run("sftp", s.testSFTP)
	t.Run("parallel", s.testParallel)
	t.Run("unreachable", s.testUnreachable)
	t.Run("interrupt", s.testInterrupt)
}

func Test_keyPEMLine(t *testing.T) {
	type args struct {
		pem string
	}
	tests := []struct {
		name  string
		args  args
		want  string
		want1 string
	}{
		{"lines", args{"-----BEGIN-----\nAAAA\nBBBBBB\n-----END-----\n"},
			`-----BEGIN-----\nAAAA\nBBBBBB\n-----END-----`, "-----BEGIN-----"},
		{"one line", args{"key"}, "key", "key"},
		{"surrounding space", args{"\n a\nbbb \n"}, `a\nbbb`, "bbb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, got1 := keyPEMLine(tt.args.pem)
			if got != tt.want {
				t.Errorf("keyPEMLine() got = %v, want %v", got, tt.want)
			}
			if got1 != tt.want1 {
				t.Errorf("keyPEMLine() got1 = %v, want %v", got1, tt.want1)
			}
		})
	}
}

func Test_diffHashes(t *testing.T) {
	type args struct {
		want map[string]string
		got  map[string]string
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{"equal", args{map[string]string{"a": "1"}, map[string]string{"a": "1"}}, nil},
		{"all kinds", args{map[string]string{"a": "1", "b": "2", "c": "3"},
			map[string]string{"b": "2", "c": "4", "d": "5"}},
			[]string{"a: missing", "c: sha256 4, want 3", "d: unexpected"}},
		{"empty", args{nil, nil}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := diffHashes(tt.args.want, tt.args.got); !reflect.DeepEqual(got,
				tt.want) {
				t.Errorf("diffHashes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_rcloneOutputs(t *testing.T) {
	type args struct {
		recs    records
		target  string
		secrets map[string][]string
		objects map[string][]string
	}
	secrets := map[string][]string{"s3": {"s3-key"}, "sftp": {"sftp-pass"}}
	objects := map[string][]string{"s3": {"one.txt", "two.bin"},
		"sftp": {"three.txt", "four.bin"}}
	object := func(source, name string) string {
		return `{"msg":"rclone output","target":"here","source":"` + source +
			`","object":"` + name + `"}`
	}
	lines := func(l ...string) records {
		return parseRecords([]byte(strings.Join(l, "\n")))
	}
	own := `{"msg":"rclone output","target":"here","source":"s3","text":"a"}`
	other := `{"msg":"rclone output","target":"here","source":"sftp","text":"b"}`
	tests := []struct {
		name  string
		args  args
		want  []string
		want1 int
		want2 int
	}{
		{"attributed", args{lines(own, other, `{"msg":"backup completed"}`), "here",
			secrets, objects}, nil, 0, 2},
		{"unattributed", args{lines(own, other, `{"msg":"rclone output","text":"c"}`),
			"here", secrets, objects}, nil, 1, 3},
		{"foreign secret", args{lines(own, `{"msg":"rclone output","target":"here",`+
			`"source":"sftp","text":"s3-key"}`), "here", secrets, objects},
			[]string{`record 2 of "sftp" holds a secret of another source`}, 0, 2},
		{"own secret", args{lines(own, `{"msg":"rclone output","target":"here",`+
			`"source":"sftp","text":"sftp-pass"}`), "here", secrets, objects}, nil, 0, 2},
		{"secret without a source", args{lines(own, other,
			`{"msg":"rclone output","text":"sftp-pass"}`), "here", secrets, objects},
			[]string{`record 3 of "" holds a secret of another source`}, 1, 3},
		{"unknown source", args{lines(own, other, `{"msg":"rclone output",`+
			`"target":"here","source":"x"}`), "here", secrets, objects},
			[]string{"record 3 of here/x"}, 0, 3},
		{"other target", args{lines(own, other, `{"msg":"rclone output",`+
			`"target":"there","source":"s3"}`), "here", secrets, objects},
			[]string{"record 3 of there/s3"}, 0, 3},
		{"foreign object", args{lines(own, other, object("sftp", "two.bin")), "here",
			secrets, objects},
			[]string{`record 3 of "sftp" has the object "two.bin" of the source "s3"`}, 0, 3},
		{"own object", args{lines(own, other, object("sftp", "four.bin")), "here",
			secrets, objects}, nil, 0, 3},
		{"own object with suffix", args{lines(own, other,
			object("s3", "two.bin.0a1b2c3d.part")), "here", secrets, objects}, nil, 0, 3},
		{"foreign object with suffix", args{lines(own, other,
			object("sftp", "two.bin.0a1b2c3d.part")), "here", secrets, objects},
			[]string{`record 3 of "sftp" has the object "two.bin.0a1b2c3d.part" of ` +
				`the source "s3"`}, 0, 3},
		{"object without a source", args{lines(own, other,
			`{"msg":"rclone output","object":"two.bin"}`), "here", secrets, objects},
			nil, 1, 3},
		{"silent source", args{lines(own), "here", secrets, objects},
			[]string{"no record of the source sftp"}, 0, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, got1, got2 := rcloneOutputs(tt.args.recs, tt.args.target,
				tt.args.secrets, tt.args.objects)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("rcloneOutputs() got = %v, want %v", got, tt.want)
			}
			if got1 != tt.want1 {
				t.Errorf("rcloneOutputs() got1 = %v, want %v", got1, tt.want1)
			}
			if got2 != tt.want2 {
				t.Errorf("rcloneOutputs() got2 = %v, want %v", got2, tt.want2)
			}
		})
	}
}

func Test_holdsSecret(t *testing.T) {
	type args struct {
		data    []byte
		secrets []string
	}
	obscured, err := obscure.Obscure("fake-pass")
	must(t, err)
	other, err := obscure.Obscure("other-pass")
	must(t, err)
	tests := []struct {
		name string
		args args
		want bool
	}{
		{"plain", args{[]byte(`{"text":"a fake-pass b"}`), []string{"fake-pass"}}, true},
		{"obscured", args{[]byte(`{"text":"pass=` + obscured + `"}`),
			[]string{"fake-pass"}}, true},
		{"other obscured", args{[]byte(`{"text":"` + other + `"}`),
			[]string{"fake-pass"}}, false},
		{"none", args{[]byte(`{"text":"Copied (new) a/b/c.bin"}`),
			[]string{"fake-pass"}}, false},
		{"no secrets", args{[]byte(`{"text":"` + obscured + `"}`), nil}, false},
		{"letters before", args{[]byte(`{"text":"abc` + obscured + `"}`),
			[]string{"fake-pass"}}, true},
		{"letters after", args{[]byte(`{"text":"` + obscured + `xyz"}`),
			[]string{"fake-pass"}}, true},
		{"letters around", args{[]byte(`{"text":"Ab-` + obscured + `_Zy9"}`),
			[]string{"fake-pass"}}, true},
		{"new line before", args{[]byte(`{"text":"a\n` + obscured + `"}`),
			[]string{"fake-pass"}}, true},
		{"other obscured with letters", args{[]byte(`{"text":"abc` + other + `xyz"}`),
			[]string{"fake-pass"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := holdsSecret(tt.args.data, tt.args.secrets); got != tt.want {
				t.Errorf("holdsSecret() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_attemptLevels(t *testing.T) {
	type args struct {
		attempts []map[string]any
	}
	level := func(l ...string) []map[string]any {
		var attempts []map[string]any
		for _, v := range l {
			attempts = append(attempts, map[string]any{"level": v})
		}
		return attempts
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{"retried", args{level("WARN", "WARN", "ERROR")}, nil},
		{"one", args{level("ERROR")},
			[]string{"1 records rclone attempt failed, want 2 or more"}},
		{"none", args{nil}, []string{"0 records rclone attempt failed, want 2 or more"}},
		{"last warn", args{level("WARN", "WARN")},
			[]string{`attempt record 2 has level "WARN", want "ERROR"`}},
		{"early error", args{level("ERROR", "ERROR")},
			[]string{`attempt record 1 has level "ERROR", want "WARN"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := attemptLevels(tt.args.attempts); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("attemptLevels() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_partialName(t *testing.T) {
	type args struct {
		file string
		name string
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{"partial", args{"big.bin", "big.bin.0a1b2c3d.part"}, true},
		{"the file", args{"big.bin", "big.bin"}, false},
		{"short hex", args{"big.bin", "big.bin.0a1b2c3.part"}, false},
		{"upper hex", args{"big.bin", "big.bin.0A1B2C3D.part"}, false},
		{"other file", args{"big.bin", "bigXbin.0a1b2c3d.part"}, false},
		{"suffix", args{"big.bin", "big.bin.0a1b2c3d.part.x"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := partialName(tt.args.file, tt.args.name); got != tt.want {
				t.Errorf("partialName() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_fileHashes(t *testing.T) {
	type args struct {
		m manifest
	}
	tests := []struct {
		name string
		args args
		want map[string]string
	}{
		{"file", args{manifest{"a": {kind: kindFile, sha256: "h1"}}},
			map[string]string{"a": "h1"}},
		{"link", args{manifest{"l": {kind: kindSymlink, target: "a"}}},
			map[string]string{"l": kindSymlink}},
		{"directory", args{manifest{"d": {kind: kindDir}}}, map[string]string{}},
		{"mixed", args{manifest{"d": {kind: kindDir}, "d/f": {kind: kindFile,
			sha256: "h2"}, "d/l": {kind: kindSymlink}}},
			map[string]string{"d/f": "h2", "d/l": kindSymlink}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fileHashes(tt.args.m); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fileHashes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_hasPartial(t *testing.T) {
	type args struct {
		dir  string
		file string
	}
	with := t.TempDir()
	for _, name := range []string{"big.bin.0a1b2c3d.part", "other.bin"} {
		must(t, os.WriteFile(filepath.Join(with, name), nil, 0o644))
	}
	without := t.TempDir()
	must(t, os.WriteFile(filepath.Join(without, "big.bin"), nil, 0o644))
	tests := []struct {
		name string
		args args
		want bool
	}{
		{"partial", args{with, "big.bin"}, true},
		{"partial of another file", args{with, "small.bin"}, false},
		{"no partial", args{without, "big.bin"}, false},
		{"no directory", args{filepath.Join(without, "missing"), "big.bin"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasPartial(tt.args.dir, tt.args.file); got != tt.want {
				t.Errorf("hasPartial() = %v, want %v", got, tt.want)
			}
		})
	}
}
