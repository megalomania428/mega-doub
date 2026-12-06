//go:build integration && linux

package integration

// cspell:ignore bwlimit doub duplicacy sshd

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"testing"
	"time"
)

// TestFiles collects a tree with the files sources of a local target and of an ssh
// target on the sshd of the test, with hooks around the collection, backs it up into a
// storage in a local directory and restores the revisions with the patched duplicacy
// CLI.
func TestFiles(t *testing.T) {
	newFilesScenario(t).run(t)
}

func Test_filesConfig_yaml(t *testing.T) {
	// editorconfig-checker-disable
	head := `---
global:
  copy_dir: "/w/copy"
  state_dir: "/w/state"
  progress: []
storage:
  url: "/w/storage"
  snapshot_id: "it"
  password: "env:MEGA_DOUB_IT_PASSWORD"
prune:
  keep: ['1:7']
targets:
  - name: here
    transport: local
    sources:
      - id: files
        type: files
        paths: ["/d/alpha", "/d/beta"]
        args: ['-a', '--delete']
        hooks:
          pre:
            command: ["sh", "/h/hook.sh", "/h/journal", "pre"]
            run_on: local
            env: ["IT_ENV_LISTED"]
          post:
            command: ["sh", "/h/hook.sh", "/h/journal", "post"]
            run_on: local
            env: ["IT_ENV_LISTED"]
  - name: loop
    transport: ssh
    host: "127.0.0.1"
    port: 2222
    user: "coder"
    auth: ['key']
    key: "file:/s/client_key"
    known_hosts: "/s/known_hosts"
    hooks:
`
	tail := `      pre:
        command: ["sh", "/h/hook.sh", "/h/journal", "pre"]
        env: ["IT_ENV_LISTED"]
      renew:
        command: ["sh", "/h/hook.sh", "/h/journal", "renew"]
        env: ["IT_ENV_LISTED"]
        timeout: 500ms
      post:
        command: ["sh", "/h/hook.sh", "/h/journal", "post"]
        env: ["IT_ENV_LISTED"]
    sources:
      - id: files
        type: files
        paths: ["/d/alpha", "/d/beta"]
        args: ['-a', '--delete', '--bwlimit=3000']
        hooks:
          pre:
            command: ["sh", "/h/hook.sh", "/h/journal", "pre"]
          post:
            command: ["sh", "/h/hook.sh", "/h/journal", "post"]
`
	// editorconfig-checker-enable
	cfg := filesConfig{
		base:    storageConfig{dir: "/w", url: "/w/storage", snapshotID: "it"},
		paths:   []string{"/d/alpha", "/d/beta"},
		hook:    []string{"sh", "/h/hook.sh", "/h/journal"},
		bwlimit: 3000,
		ssh: sshTarget{port: 2222, user: "coder", key: "/s/client_key",
			knownHosts: "/s/known_hosts"},
	}
	frozen := cfg
	frozen.maxFreeze = "1s"
	tests := []struct {
		name string
		c    filesConfig
		want string
	}{
		{
			name: "without max_freeze",
			c:    cfg,
			want: head + tail,
		},
		{
			name: "with max_freeze",
			c:    frozen,
			want: head + "      max_freeze: 1s\n" + tail,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.yaml(); got != tt.want {
				t.Errorf("filesConfig.yaml() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_parseJournal(t *testing.T) {
	pre := "1733400000.000000001 phase=pre target=loop source= run=r1 instance=i " +
		"attempt=1 lease= listed=listed-value hidden= cmd=pre ssh=2222\n"
	post := "1733400002.500000000 phase=post target=loop source=files run=r1 " +
		"instance=i attempt=1 lease=lease-r1 listed= hidden= cmd=post ssh=\n"
	type args struct {
		data []byte
	}
	tests := []struct {
		name    string
		args    args
		want    []hookCall
		wantErr bool
	}{
		{
			name: "calls and a line being written",
			args: args{data: []byte(pre + "\n" + post + "1733400003.0")},
			want: []hookCall{
				{at: time.Unix(1733400000, 1), phase: "pre", target: "loop", run: "r1",
					instance: "i", attempt: "1", listed: "listed-value", cmd: "pre",
					ssh: "2222"},
				{at: time.Unix(1733400002, 500000000), phase: "post", target: "loop",
					source: "files", run: "r1", instance: "i", attempt: "1",
					lease: "lease-r1", cmd: "post"},
			},
		},
		{
			name: "empty journal",
		},
		{
			name:    "time without nanoseconds",
			args:    args{data: []byte("1733400000 phase=pre\n")},
			wantErr: true,
		},
		{
			name:    "unknown word",
			args:    args{data: []byte("1733400000.000000001 phase=pre other\n")},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseJournal(tt.args.data)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseJournal() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseJournal() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_records_find(t *testing.T) {
	target := `{"msg":"rsync stats","target":"loop","source":"files","files":3}`
	other := `{"msg":"rsync stats","target":"here","source":"files","files":2}`
	window := `{"msg":"freeze window exceeded","target":"loop","max_freeze":"1s"}`
	recs := records{
		{msg: "rsync stats", raw: json.RawMessage(target)},
		{msg: "rsync stats", raw: json.RawMessage(other)},
		{msg: "freeze window exceeded", raw: json.RawMessage(window)},
	}
	type args struct {
		msg   string
		match map[string]string
	}
	tests := []struct {
		name string
		r    records
		args args
		want []map[string]any
	}{
		{
			name: "fields of the target",
			r:    recs,
			args: args{msg: "rsync stats", match: map[string]string{"target": "loop"}},
			want: []map[string]any{{"msg": "rsync stats", "target": "loop",
				"source": "files", "files": float64(3)}},
		},
		{
			name: "all records of the message",
			r:    recs,
			args: args{msg: "rsync stats"},
			want: []map[string]any{
				{"msg": "rsync stats", "target": "loop", "source": "files",
					"files": float64(3)},
				{"msg": "rsync stats", "target": "here", "source": "files",
					"files": float64(2)},
			},
		},
		{
			name: "empty value matches a missing field",
			r:    recs,
			args: args{msg: "freeze window exceeded",
				match: map[string]string{"target": "loop", "source": ""}},
			want: []map[string]any{{"msg": "freeze window exceeded", "target": "loop",
				"max_freeze": "1s"}},
		},
		{
			name: "empty value does not match a set field",
			r:    recs,
			args: args{msg: "rsync stats", match: map[string]string{"source": ""}},
		},
		{
			name: "field that is not a string",
			r:    recs,
			args: args{msg: "rsync stats", match: map[string]string{"files": "3"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.r.find(tt.args.msg, tt.args.match); !reflect.DeepEqual(got,
				tt.want) {
				t.Errorf("records.find() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_exitCode(t *testing.T) {
	sh := requireProgram(t, "sh")
	type args struct {
		err error
	}
	tests := []struct {
		name string
		args args
		want int
	}{
		{
			name: "success",
			args: args{err: exec.Command(sh, "-c", "exit 0").Run()},
			want: 0,
		},
		{
			name: "exit code",
			args: args{err: exec.Command(sh, "-c", "exit 3").Run()},
			want: 3,
		},
		{
			name: "signal",
			args: args{err: exec.Command(sh, "-c", "kill -KILL $$").Run()},
			want: -1,
		},
		{
			name: "no process",
			args: args{err: exec.Command("/nonexistent/mega-doub-it").Run()},
			want: -1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := exitCode(tt.args.err); got != tt.want {
				t.Errorf("exitCode() = %v, want %v", got, tt.want)
			}
		})
	}
}
