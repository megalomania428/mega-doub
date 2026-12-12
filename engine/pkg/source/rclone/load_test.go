// cspell:ignore bwlimit tpslimit

package rclone

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
	"github.com/megalomania428/mega-doub/pkg/config"
)

// editorconfig-checker-disable

// loadText is a configuration with rclone sources in a local target with sudo and in an
// ssh target.
const loadText = `targets:
  - name: db
    transport: local
    sudo: true
    sources:
      - type: rclone
        id: artifacts
        remote:
          type: s3
          options:
            provider: AWS
            secret_access_key: fake-key
          secrets:
            access_key_id: env:S3_ID
        path: bucket/prefix
        filters: ['+ /releases/**', '- *']
        flags:
          bwlimit: 10M
          dry_run: 'true'
      - type: rclone
        id: photos
        remote:
          type: sftp
          secrets:
            host: env:SFTP_HOST
        flags:
          bwlimit: 10M
  - name: web
    transport: ssh
    host: web.example.invalid
    user: backup
    known_hosts: /etc/mega-doub/known_hosts
    auth: [agent]
    sources:
      - type: rclone
        id: docs
        remote:
          type: memory
        filter_syntax: regexp
        filters: ['- \.tmp$']
        delete_removed: false
        flags:
          bwlimit: 1M
          tpslimit: '2'
`

// editorconfig-checker-enable

func TestRegister(t *testing.T) {
	Register()
	Register()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(loadText), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	result := config.Validate(loaded)
	// sourceEntries returns the path and the message of the problems of the sources.
	sourceEntries := func(problems []config.Problem) []string {
		var entries []string
		for _, p := range problems {
			if strings.Contains(p.Path, ".sources[") {
				entries = append(entries, p.Path+": "+p.Message)
			}
		}
		slices.Sort(entries)
		return entries
	}
	wantProblems := []string{
		"targets[0].sources[0].flags.dry_run: " + msgManaged,
		"targets[0].sources[0].remote.options.secret_access_key: " + msgSecret,
	}
	if got := sourceEntries(result.Problems); !reflect.DeepEqual(got, wantProblems) {
		t.Errorf("source problems = %q, want %q", got, wantProblems)
	}
	wantWarnings := []string{
		"targets[0].sources[0]: " + msgSudo,
		"targets[0].sources[1].flags.bwlimit: " + msgLimit + "1Mi",
		"targets[0].sources[1]: " + msgSudo,
		"targets[1].sources[0].flags.bwlimit: " + msgLimit + "1Mi",
		"targets[1].sources[0]: " + msgSSH,
	}
	if got := sourceEntries(result.Warnings); !reflect.DeepEqual(got, wantWarnings) {
		t.Errorf("source warnings = %q, want %q", got, wantWarnings)
	}
	for _, w := range result.Warnings {
		if strings.HasSuffix(w.Path, ".flags.bwlimit") && w.Line == 0 {
			t.Errorf("warning %v has no position", w)
		}
	}
	limits, _ := ProcessLimits(loaded.Config)
	if want := (rclonex.Limits{BwLimit: "1Mi", TPSLimit: "2"}); limits != want {
		t.Errorf("ProcessLimits() = %+v, want %+v", limits, want)
	}
	docs, ok := loaded.Config.Targets[1].Sources[0].(Config)
	if !ok {
		t.Fatalf("source docs is %T, want Config", loaded.Config.Targets[1].Sources[0])
	}
	want := shown{SourceBase: config.SourceBase{Type: Type, ID: "docs"},
		Remote: Remote{Type: "memory"}, FilterSyntax: "regexp",
		Filters: []string{`- \.tmp$`}, DeleteRemoved: false,
		Flags: map[string]string{"bwlimit": "1M", "tpslimit": "2"}}
	if got := effective(docs); !reflect.DeepEqual(got, want) {
		t.Errorf("effective() = %#v, want %#v", got, want)
	}
}

func TestRegister_secretPathWithProblem(t *testing.T) {
	Register()
	text := "storage:\n  url: /srv/storage\n  snapshot_id: main\n" +
		"  password: env:PASSWORD\ntargets:\n  - name: db\n    transport: local\n" +
		"    sources:\n      - type: rclone\n        id: one\n        remote:\n" +
		"          type: sftp\n          secrets:\n            ssh: 'env:'\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	const secretPath = "targets[0].sources[0].remote.secrets.ssh"
	var got []config.Problem
	for _, p := range config.Validate(loaded).Problems {
		if p.Path == secretPath {
			got = append(got, p)
		}
	}
	if len(got) != 1 || got[0].Message != msgForbidden {
		t.Errorf("problems at %s = %v, want one: %s", secretPath, got, msgForbidden)
	}
}
