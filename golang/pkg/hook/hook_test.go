// cspell:ignore doub

package hook

import (
	"strings"
	"testing"
	"time"
)

func TestNewGuard(t *testing.T) {
	type args struct {
		opts []Option
	}
	local := Hook{Command: []string{"true"}, RunOn: RunOnLocal}
	tests := []struct {
		name    string
		args    args
		wantErr string
	}{
		{name: "minimal", args: args{opts: []Option{WithScope(testScope)}}},
		{name: "local hooks without transports", args: args{opts: []Option{
			WithScope(testScope), WithPre(local), WithPost(local), nil}}},
		{name: "no target", args: args{opts: []Option{WithScope(Scope{RunID: "r"})}},
			wantErr: "target of the scope is required"},
		{name: "no run id", args: args{opts: []Option{WithScope(Scope{Target: "t"})}},
			wantErr: "run id of the scope is required"},
		{name: "target hook without transport", args: args{opts: []Option{
			WithScope(testScope), WithPre(Hook{Command: []string{"true"}})}},
			wantErr: "pre hook: target transport is required"},
		{name: "empty command", args: args{opts: []Option{WithScope(testScope),
			WithPost(Hook{Command: []string{""}, RunOn: RunOnLocal})}},
			wantErr: "post hook: command is required"},
		{name: "negative timeout", args: args{opts: []Option{WithScope(testScope),
			WithPre(Hook{Command: []string{"true"}, RunOn: RunOnLocal, Timeout: -time.Second})}},
			wantErr: "pre hook: timeout -1s is negative"},
		{name: "negative retries", args: args{opts: []Option{WithScope(testScope),
			WithPre(Hook{Command: []string{"true"}, RunOn: RunOnLocal, Retries: -1})}},
			wantErr: "pre hook: retries -1 is negative"},
		{name: "bad run_on", args: args{opts: []Option{WithScope(testScope),
			WithPre(Hook{Command: []string{"true"}, RunOn: "remote"})}},
			wantErr: `pre hook: run_on "remote" is neither target nor local`},
		{name: "reserved env name", args: args{opts: []Option{WithScope(testScope),
			WithPre(Hook{Command: []string{"true"}, RunOn: RunOnLocal,
				Env: []string{"MEGA_DOUB_TOKEN"}})}},
			wantErr: `pre hook: env: "MEGA_DOUB_TOKEN" has the reserved prefix MEGA_DOUB_`},
		{name: "bad env name", args: args{opts: []Option{WithScope(testScope),
			WithPre(Hook{Command: []string{"true"}, RunOn: RunOnLocal,
				Env: []string{"1TOKEN"}})}},
			wantErr: `pre hook: env: "1TOKEN" is not a variable name`},
		{name: "reserved target variable", args: args{opts: []Option{WithScope(testScope),
			WithTargetVars(map[string]string{"MEGA_DOUB_X": "1"})}},
			wantErr: `target variable: "MEGA_DOUB_X" has the reserved prefix MEGA_DOUB_`},
		{name: "bad target variable", args: args{opts: []Option{WithScope(testScope),
			WithTargetVars(map[string]string{"A-B": "1"})}},
			wantErr: `target variable: "A-B" is not a variable name`},
		{name: "env name that the target sets", args: args{opts: []Option{
			WithScope(testScope), WithTargetVars(map[string]string{"TOKEN": "1"}),
			WithPre(Hook{Command: []string{"true"}, RunOn: RunOnLocal,
				Env: []string{"TOKEN"}})}}},
		{name: "renew without pre", args: args{opts: []Option{WithScope(testScope),
			WithRenew(local), WithPost(local)}},
			wantErr: "renew hook: pre hook is required"},
		{name: "negative every", args: args{opts: []Option{WithScope(testScope),
			WithPre(local), WithRenew(Hook{Command: []string{"true"}, RunOn: RunOnLocal,
				Every: -time.Second})}},
			wantErr: "renew hook: every -1s is negative"},
		{name: "renew hook without transport", args: args{opts: []Option{
			WithScope(testScope), WithPre(local), WithRenew(Hook{Command: []string{"true"}})}},
			wantErr: "renew hook: target transport is required"},
		{name: "marker of a bad source", args: args{opts: []Option{
			WithScope(Scope{RunID: "r", Target: "t", Source: "a/b"}), WithMarkerDir("hooks"),
			WithPre(local), WithPost(local)}},
			wantErr: `marker: source "a/b" is not a file name`},
		{name: "marker of a dot target", args: args{opts: []Option{
			WithScope(Scope{RunID: "r", Target: ".t"}), WithMarkerDir("hooks"),
			WithPre(local), WithPost(local)}},
			wantErr: `marker: target ".t" is not a file name`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewGuard(tt.args.opts...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("NewGuard() error = %v, want %q", err, tt.wantErr)
				}
				if got != nil {
					t.Errorf("NewGuard() = %v, want nil", got)
				}
				return
			}
			if err != nil || got == nil {
				t.Fatalf("NewGuard() = %v, %v, want a guard", got, err)
			}
			if strings.Join(got.Masks(), ",") != "" || len(got.Vars()) != 0 {
				t.Errorf("new guard has masks %v and vars %v", got.Masks(), got.Vars())
			}
		})
	}
}
