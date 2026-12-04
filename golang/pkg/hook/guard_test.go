// cspell:ignore doub frobnicate

package hook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megalomania428/mega-doub/pkg/retry"
	"github.com/megalomania428/mega-doub/pkg/source"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// markBody appends MEGA_DOUB_PHASE to the file of the first argument of a script.
const markBody = `printf '%s\n' "$MEGA_DOUB_PHASE" >> "$1"`

// errWork is the error of the work of the tests.
var errWork = errors.New("work failed")

// phaseFile is the file where the hooks of a test mark their phases.
type phaseFile string

// hook returns a local hook that runs markBody and then body with f as the first
// argument.
func (f phaseFile) hook(t *testing.T, body string) Hook {
	t.Helper()
	return Hook{Command: []string{script(t, markBody+"\n"+body), string(f)},
		RunOn: RunOnLocal}
}

// setup is what a case of a test of Do builds in its temporary directory.
type setup struct {
	opts []Option
	work Work
}

func TestGuard_Do(t *testing.T) {
	requirePrograms(t, "sh")
	type fields struct {
		build func(t *testing.T, out string) setup
	}
	type args struct {
		canceled bool
	}
	ok := func(context.Context, func(context.Context) error) error { return nil }
	tests := []struct {
		name       string
		fields     fields
		args       args
		wantPhases []string
		wantIs     error
		wantSkip   string
		wantErr    []string
	}{
		{name: "pre work post", fields: fields{build: func(t *testing.T, out string) setup {
			return setup{opts: []Option{WithPre(phaseFile(out).hook(t, "")),
				WithPost(phaseFile(out).hook(t, ""))}, work: ok}
		}}, wantPhases: []string{PhasePre, PhasePost}},
		{name: "work error", fields: fields{build: func(t *testing.T, out string) setup {
			return setup{opts: []Option{WithPre(phaseFile(out).hook(t, "")),
				WithPost(phaseFile(out).hook(t, ""))},
				work: func(context.Context, func(context.Context) error) error {
					return errWork
				}}
		}}, wantPhases: []string{PhasePre, PhasePost}, wantIs: errWork},
		{name: "pre fails", fields: fields{build: func(t *testing.T, out string) setup {
			return setup{opts: []Option{WithPre(phaseFile(out).hook(t, "exit 3")),
				WithPost(phaseFile(out).hook(t, ""))}, work: nil}
		}}, wantPhases: []string{PhasePre, PhasePost}, wantErr: []string{"pre hook: ",
			"exit code 3"}},
		{name: "skip", fields: fields{build: func(t *testing.T, out string) setup {
			return setup{opts: []Option{
				WithPre(phaseFile(out).hook(t, "echo '::mega-doub::skip maintenance window'")),
				WithPost(phaseFile(out).hook(t, ""))}, work: nil}
		}}, wantPhases: []string{PhasePre, PhasePost}, wantSkip: "maintenance window"},
		{name: "skip and failed post", fields: fields{build: func(t *testing.T,
			out string) setup {
			return setup{opts: []Option{
				WithPre(phaseFile(out).hook(t, "echo '::mega-doub::skip maintenance window'")),
				WithPost(phaseFile(out).hook(t, "exit 4"))}, work: nil}
		}}, wantPhases: []string{PhasePre, PhasePost},
			wantErr: []string{"skipped: maintenance window", "post hook: ", "exit code 4"}},
		{name: "skip of work", fields: fields{build: func(t *testing.T, out string) setup {
			return setup{opts: []Option{WithPost(phaseFile(out).hook(t, ""))},
				work: func(context.Context, func(context.Context) error) error {
					return &source.SkipError{Reason: "empty"}
				}}
		}}, wantPhases: []string{PhasePost}, wantSkip: "empty"},
		{name: "skip of work and failed post", fields: fields{build: func(t *testing.T,
			out string) setup {
			return setup{opts: []Option{WithPost(phaseFile(out).hook(t, "exit 4"))},
				work: func(context.Context, func(context.Context) error) error {
					return &source.SkipError{Reason: "empty"}
				}}
		}}, wantPhases: []string{PhasePost},
			wantErr: []string{"skipped: empty", "post hook: ", "exit code 4"}},
		{name: "post only, release does nothing", fields: fields{build: func(t *testing.T,
			out string) setup {
			return setup{opts: []Option{WithPost(phaseFile(out).hook(t, ""))},
				work: func(ctx context.Context, release func(context.Context) error) error {
					if err := release(ctx); err != nil {
						return err
					}
					if got := readLines(t, out); len(got) != 0 {
						t.Errorf("phases after release = %v, want none", got)
					}
					return nil
				}}
		}}, wantPhases: []string{PhasePost}},
		{name: "early release", fields: fields{build: func(t *testing.T, out string) setup {
			return setup{opts: []Option{WithPre(phaseFile(out).hook(t, "")),
				WithPost(phaseFile(out).hook(t, ""))},
				work: func(ctx context.Context, release func(context.Context) error) error {
					if err := release(ctx); err != nil {
						return err
					}
					if got := readLines(t, out); !slices.Equal(got,
						[]string{PhasePre, PhasePost}) {
						t.Errorf("phases after release = %v, want pre and post", got)
					}
					return release(ctx)
				}}
		}}, wantPhases: []string{PhasePre, PhasePost}},
		{name: "repeated release of failed post", fields: fields{build: func(t *testing.T,
			out string) setup {
			return setup{opts: []Option{WithPre(phaseFile(out).hook(t, "")),
				WithPost(phaseFile(out).hook(t, "exit 4"))},
				work: func(ctx context.Context, release func(context.Context) error) error {
					first, second := release(ctx), release(ctx)
					if first == nil || first != second {
						t.Errorf("release() = %v, then %v, want one error", first, second)
					}
					return nil
				}}
		}}, wantPhases: []string{PhasePre, PhasePost},
			wantErr: []string{"post hook: ", "exit code 4"}},
		{name: "canceled work", fields: fields{build: func(t *testing.T, out string) setup {
			return setup{opts: []Option{WithPost(phaseFile(out).hook(t, ""))},
				work: func(ctx context.Context, _ func(context.Context) error) error {
					return ctx.Err()
				}}
		}}, args: args{canceled: true}, wantPhases: []string{PhasePost},
			wantIs: context.Canceled},
		{name: "canceled work, failed post is not retried", fields: fields{
			build: func(t *testing.T, out string) setup {
				post := phaseFile(out).hook(t, "exit 4")
				post.Retries = 2
				return setup{opts: []Option{WithPost(post), WithRetry(fastRetry())},
					work: func(ctx context.Context, _ func(context.Context) error) error {
						return ctx.Err()
					}}
			}}, args: args{canceled: true}, wantPhases: []string{PhasePost},
			wantIs: context.Canceled, wantErr: []string{"post hook: ", "exit code 4"}},
		{name: "skip and error of work, failed post", fields: fields{
			build: func(t *testing.T, out string) setup {
				return setup{opts: []Option{WithPost(phaseFile(out).hook(t, "exit 4"))},
					work: func(context.Context, func(context.Context) error) error {
						return errors.Join(&source.SkipError{Reason: "empty"}, errWork)
					}}
			}}, wantPhases: []string{PhasePost}, wantIs: errWork,
			wantErr: []string{"skipped: empty", "post hook: ", "exit code 4"}},
		{name: "canceled pre", fields: fields{build: func(t *testing.T, out string) setup {
			return setup{opts: []Option{WithPre(phaseFile(out).hook(t, "")),
				WithPost(phaseFile(out).hook(t, ""))}, work: nil}
		}}, args: args{canceled: true}, wantPhases: []string{PhasePost},
			wantIs: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			s := tt.fields.build(t, out)
			worked := false
			work := func(ctx context.Context, release func(context.Context) error) error {
				worked = true
				if s.work == nil {
					t.Error("work runs, want no work")
					return nil
				}
				return s.work(ctx, release)
			}
			log := newRecordLog()
			g, err := NewGuard(append(baseOptions(log), s.opts...)...)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.args.canceled {
				cancel()
			}
			err = g.Do(ctx, work)
			if got := readLines(t, out); !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
			if worked != (s.work != nil) {
				t.Errorf("work ran = %v, want %v", worked, s.work != nil)
			}
			var skip *source.SkipError
			if isSkip := errors.As(err, &skip); isSkip != (tt.wantSkip != "") {
				t.Errorf("Do() error = %v, skip = %v, want skip %q", err, isSkip, tt.wantSkip)
			} else if isSkip && skip.Reason != tt.wantSkip {
				t.Errorf("skip reason = %q, want %q", skip.Reason, tt.wantSkip)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Do() error = %v, want %v", err, tt.wantIs)
			}
			if tt.wantIs == nil && tt.wantSkip == "" && len(tt.wantErr) == 0 && err != nil {
				t.Errorf("Do() error = %v, want nil", err)
			}
			for _, part := range tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), part) {
					t.Errorf("Do() error = %v, want %q in it", err, part)
				}
			}
			if got := log.records(t, "hook failed"); tt.args.canceled && len(got) != 0 {
				t.Errorf("hook failed records = %v, want none after the cancellation", got)
			}
			if err := g.Do(ctx, work); err == nil || err.Error() != "guard is already used" {
				t.Errorf("second Do() error = %v, want guard is already used", err)
			}
		})
	}
}

func TestGuard_Do_panic(t *testing.T) {
	requirePrograms(t, "sh")
	out := outFile(t)
	f := phaseFile(out)
	g, err := NewGuard(append(baseOptions(newRecordLog()), WithPre(f.hook(t, "")),
		WithPost(f.hook(t, "")))...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != "boom" {
			t.Errorf("recover() = %v, want boom", r)
		}
		if got := readLines(t, out); !slices.Equal(got, []string{PhasePre, PhasePost}) {
			t.Errorf("phases = %v, want pre and post", got)
		}
	}()
	_ = g.Do(context.Background(), func(context.Context, func(context.Context) error) error {
		panic("boom")
	})
	t.Error("Do() returns, want a panic")
}

func TestGuard_Do_env(t *testing.T) {
	requirePrograms(t, "sh")
	t.Setenv("HOOK_TEST_INHERITED", "inherited")
	t.Setenv("HOOK_TEST_LISTED", "listed")
	// The test sets HOOK_TEST_SET by its hooks, so a value from outside must not count.
	t.Setenv("HOOK_TEST_SET", "")
	if err := os.Unsetenv("HOOK_TEST_SET"); err != nil {
		t.Fatal(err)
	}
	const show = `printf '%s\n' "$MEGA_DOUB_INSTANCE" "$MEGA_DOUB_RUN_ID" ` +
		`"$MEGA_DOUB_TARGET" "${MEGA_DOUB_SOURCE-unset}" "$MEGA_DOUB_PHASE" ` +
		`"$MEGA_DOUB_ATTEMPT" "${HOOK_TEST_INHERITED-unset}" "${HOOK_TEST_LISTED-unset}" ` +
		`"${HOOK_TEST_SET-unset}" >> "$1"`
	type args struct {
		target transport.Transport
		runOn  string
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{name: "local inherits", args: args{target: transport.NewLocal(), runOn: RunOnLocal},
			want: []string{"test-instance", "test-run", "test-target", "", "pre", "1",
				"inherited", "listed", "unset",
				"test-instance", "test-run", "test-target", "", "post", "1",
				"inherited", "listed", "a b=c"}},
		{name: "target local inherits", args: args{target: transport.NewLocal()},
			want: []string{"test-instance", "test-run", "test-target", "", "pre", "1",
				"inherited", "listed", "unset",
				"test-instance", "test-run", "test-target", "", "post", "1",
				"inherited", "listed", "a b=c"}},
		{name: "ssh gets env names only", args: args{target: sshStub{}},
			want: []string{"test-instance", "test-run", "test-target", "", "pre", "1",
				"unset", "listed", "unset",
				"test-instance", "test-run", "test-target", "", "post", "1",
				"unset", "listed", "a b=c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			env := []string{"HOOK_TEST_LISTED", "HOOK_TEST_MISSING"}
			pre := Hook{Command: []string{script(t, show+
				"\necho '::mega-doub::set HOOK_TEST_SET=a b=c'"), out},
				RunOn: tt.args.runOn, Env: env}
			post := Hook{Command: []string{script(t, show), out}, RunOn: tt.args.runOn,
				Env: env}
			log := newRecordLog()
			g, err := NewGuard(append(baseOptions(log), WithPre(pre), WithPost(post),
				WithTargetTransport(tt.args.target))...)
			if err != nil {
				t.Fatal(err)
			}
			if err := g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got := readLines(t, out); !slices.Equal(got, tt.want) {
				t.Errorf("environment = %q, want %q", got, tt.want)
			}
			// The guard of a source sees the variables of its target.
			sourceOut := outFile(t)
			scope := testScope
			scope.Source = "test-source"
			sg, err := NewGuard(WithScope(scope), WithLogger(log.logger),
				WithTargetTransport(tt.args.target), WithTargetVars(g.Vars()),
				WithPre(Hook{Command: []string{script(t,
					`printf '%s\n' "$HOOK_TEST_SET" "$MEGA_DOUB_SOURCE" > "$1"`+
						"\necho hello"), sourceOut}, RunOn: tt.args.runOn}))
			if err != nil {
				t.Fatal(err)
			}
			if err := sg.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got := readLines(t, sourceOut); !slices.Equal(got,
				[]string{"a b=c", "test-source"}) {
				t.Errorf("source environment = %q, want a b=c and test-source", got)
			}
			records := log.records(t, "hook output")
			if len(records) != 1 || records[0]["source"] != "test-source" ||
				records[0]["target"] != "test-target" || records[0]["line"] != "hello" {
				t.Errorf("hook output records = %v, want hello of test-source", records)
			}
		})
	}
}

func TestGuard_Do_protocol(t *testing.T) {
	requirePrograms(t, "sh")
	type args struct {
		phase       string
		body        string
		targetMasks []string
		// renew adds a renew hook, which renew-every of pre needs.
		renew bool
	}
	long := strings.Repeat("t", 100)
	// limitBody prints the command warn of size bytes with the line break lineBreak.
	limitBody := func(size int, lineBreak string) string {
		return fmt.Sprintf("printf '%s %%0%dd%s' 0", commandPrefix+commandWarn,
			size-len(commandPrefix+commandWarn+" "), lineBreak)
	}
	limitText := strings.Repeat("0", lineLimit-len(commandPrefix+commandWarn+" "))
	tests := []struct {
		name         string
		args         args
		wantErr      string
		wantSkip     bool
		wantVars     map[string]string
		wantWarnings []string
		wantRenew    time.Duration
		wantOutput   []string
		wantMasks    []string
	}{
		{name: "pre commands", args: args{phase: PhasePre, renew: true, body: `
echo '::mega-doub::set A=1'
echo '::mega-doub::set EMPTY='
echo '::mega-doub::mask secret-x1'
echo '::mega-doub::warn disk secret-x1 low'
echo '::mega-doub::renew-every 90s'
echo 'plain secret-x1'`},
			wantVars:     map[string]string{"A": "1", "EMPTY": ""},
			wantWarnings: []string{"disk *** low"}, wantRenew: 90 * time.Second,
			wantOutput: []string{"stdout plain ***"}, wantMasks: []string{"secret-x1"}},
		{name: "pre skip", args: args{phase: PhasePre, body: "echo '::mega-doub::skip off'"},
			wantSkip: true},
		{name: "post mask and warn", args: args{phase: PhasePost, body: `
echo '::mega-doub::mask secret-x1'
echo '::mega-doub::warn done secret-x1'`},
			wantWarnings: []string{"done ***"}, wantMasks: []string{"secret-x1"}},
		{name: "post set", args: args{phase: PhasePost, body: "echo '::mega-doub::set A=1'"},
			wantErr: `post hook: stdout line 1: command "set": not allowed in phase post`},
		{name: "post skip", args: args{phase: PhasePost, body: "echo '::mega-doub::skip x'"},
			wantErr: `post hook: stdout line 1: command "skip": not allowed in phase post`},
		{name: "post renew-every", args: args{phase: PhasePost,
			body: "echo '::mega-doub::renew-every 1m'"},
			wantErr: `command "renew-every": not allowed in phase post`},
		{name: "unknown", args: args{phase: PhasePre,
			body: "echo hello\necho '::mega-doub::frobnicate now'"},
			wantErr:    `pre hook: stdout line 2: unknown command`,
			wantOutput: []string{"stdout hello"}},
		{name: "set without value", args: args{phase: PhasePre,
			body: "echo '::mega-doub::set A'"},
			wantErr: `command "set": invalid argument`},
		{name: "set of reserved name", args: args{phase: PhasePre,
			body: "echo '::mega-doub::set MEGA_DOUB_X=1'"},
			wantErr: `command "set": reserved variable name`},
		{name: "set of bad name", args: args{phase: PhasePre,
			body: "echo '::mega-doub::set secret-x4=1'"},
			wantErr: `command "set": invalid variable name`},
		{name: "set with NUL", args: args{phase: PhasePre,
			body: `printf '::mega-doub::set A=x\000y\n'`},
			wantErr: `pre hook: stdout line 1: command "set": invalid variable value`},
		{name: "zero renew-every", args: args{phase: PhasePre,
			body: "echo '::mega-doub::renew-every 0s'"},
			wantErr: `command "renew-every": non-positive duration`},
		{name: "bad renew-every", args: args{phase: PhasePre,
			body: "echo '::mega-doub::renew-every soon'"},
			wantErr: `pre hook: stdout line 1: command "renew-every": invalid duration`},
		{name: "masked argument of a failed command", args: args{phase: PhasePre, body: `
echo '::mega-doub::renew-every secret-x3'
echo '::mega-doub::mask secret-x3'`},
			wantErr:   `command "renew-every": invalid duration`,
			wantMasks: []string{"secret-x3"}},
		{name: "empty warn", args: args{phase: PhasePre, body: "echo '::mega-doub::warn'"},
			wantErr: `command "warn": empty argument`},
		{name: "empty mask", args: args{phase: PhasePre, body: "echo '::mega-doub::mask '"},
			wantErr: `command "mask": empty argument`},
		{name: "command on stderr is output", args: args{phase: PhasePre,
			body: "echo '::mega-doub::frobnicate' >&2"},
			wantOutput: []string{"stderr ::mega-doub::frobnicate"}},
		{name: "crlf and last line without line feed", args: args{phase: PhasePre,
			renew: true, body: `printf '::mega-doub::set A=1\r\n::mega-doub::renew-every 3m'`},
			wantVars: map[string]string{"A": "1"}, wantRenew: 3 * time.Minute},
		{name: "mask after a failed command", args: args{phase: PhasePre, body: `
echo '::mega-doub::frobnicate'
echo '::mega-doub::mask secret-x2'
echo '::mega-doub::set B=2'
echo 'value secret-x2'`},
			wantErr:    `stdout line 1: unknown command`,
			wantOutput: []string{"stdout value ***"}, wantMasks: []string{"secret-x2"}},
		{name: "long mask after a failed command", args: args{phase: PhasePre,
			targetMasks: []string{long}, body: `
echo '::mega-doub::frobnicate'
printf '::mega-doub::mask %04150d\n' 0`},
			wantErr: `stdout line 1: unknown command`, wantMasks: []string{long}},
		{name: "unknown command named by a later mask", args: args{phase: PhasePre, body: `
n=secret-x6$(printf '%0100d' 0)
echo "::mega-doub::$n now"
echo "::mega-doub::mask $n"`},
			wantErr:   `pre hook: stdout line 1: unknown command`,
			wantMasks: []string{"secret-x6" + strings.Repeat("0", 100)}},
		{name: "unknown command named by a later mask with a space", args: args{
			phase: PhasePre, body: `
echo '::mega-doub::secret-x7 part now'
echo '::mega-doub::mask secret-x7 part'`},
			wantErr:   `pre hook: stdout line 1: unknown command`,
			wantMasks: []string{"secret-x7 part"}},
		{name: "long known command", args: args{phase: PhasePre,
			body: `printf '::mega-doub::warn %04100d\n' 0`},
			wantErr: `pre hook: stdout line 1: command "warn": line is longer than 4096 bytes`},
		{name: "command of the limit length with LF", args: args{phase: PhasePre,
			body: limitBody(lineLimit, `\n`)}, wantWarnings: []string{limitText}},
		{name: "command of the limit length with CRLF", args: args{phase: PhasePre,
			body: limitBody(lineLimit, `\r\n`)}, wantWarnings: []string{limitText}},
		{name: "command over the limit with LF", args: args{phase: PhasePre,
			body: limitBody(lineLimit+1, `\n`)},
			wantErr: `command "warn": line is longer than 4096 bytes`},
		{name: "command over the limit with CRLF", args: args{phase: PhasePre,
			body: limitBody(lineLimit+1, `\r\n`)},
			wantErr: `command "warn": line is longer than 4096 bytes`},
		{name: "failed attempt keeps nothing", args: args{phase: PhasePre, body: `
echo '::mega-doub::set A=1'
echo '::mega-doub::renew-every 1m'
exit 1`},
			wantErr: "pre hook: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := Hook{Command: []string{script(t, tt.args.body)}, RunOn: RunOnLocal}
			opt := WithPre(h)
			if tt.args.phase == PhasePost {
				opt = WithPost(h)
			}
			log := newRecordLog()
			opts := []Option{opt, WithTargetMasks(tt.args.targetMasks...)}
			if tt.args.renew {
				opts = append(opts, WithRenew(Hook{Command: []string{"true"},
					RunOn: RunOnLocal}))
			}
			g, err := NewGuard(append(baseOptions(log), opts...)...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				return nil
			})
			// Every value in the scripts that starts with secret-x is hidden or rejected.
			if err != nil && strings.Contains(err.Error(), "secret-x") ||
				strings.Contains(log.text(), "secret-x") {
				t.Errorf("Do() error = %v or the log %s holds a secret-x value", err,
					log.text())
			}
			if got := g.Masks(); !slices.Equal(got, tt.wantMasks) {
				t.Errorf("Masks() = %q, want %q", got, tt.wantMasks)
			}
			var skip *source.SkipError
			switch {
			case tt.wantSkip:
				if !errors.As(err, &skip) {
					t.Errorf("Do() error = %v, want a skip", err)
				}
			case tt.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Do() error = %v, want %q in it", err, tt.wantErr)
				}
			case err != nil:
				t.Errorf("Do() error = %v, want nil", err)
			}
			wantVars := tt.wantVars
			if wantVars == nil {
				wantVars = map[string]string{}
			}
			if got := g.Vars(); !maps.Equal(got, wantVars) {
				t.Errorf("Vars() = %v, want %v", got, wantVars)
			}
			if got := g.Warnings(); !slices.Equal(got, tt.wantWarnings) {
				t.Errorf("Warnings() = %q, want %q", got, tt.wantWarnings)
			}
			if got := g.RenewEvery(); got != tt.wantRenew {
				t.Errorf("RenewEvery() = %v, want %v", got, tt.wantRenew)
			}
			var output []string
			for _, r := range log.records(t, "hook output") {
				output = append(output, r["stream"].(string)+" "+r["line"].(string))
				if r["phase"] != tt.args.phase || r["target"] != "test-target" {
					t.Errorf("hook output record %v, want phase %s of test-target", r,
						tt.args.phase)
				}
				if _, ok := r["source"]; ok {
					t.Errorf("hook output record %v has source, want none", r)
				}
			}
			if !slices.Equal(output, tt.wantOutput) {
				t.Errorf("hook output = %q, want %q", output, tt.wantOutput)
			}
			records := log.records(t, "hook warning")
			if len(records) != len(tt.wantWarnings) {
				t.Errorf("hook warning records = %v, want texts %q", records, tt.wantWarnings)
			}
			for i, r := range records {
				if i >= len(tt.wantWarnings) || r["text"] != tt.wantWarnings[i] ||
					r["level"] != "WARN" || r["phase"] != tt.args.phase {
					t.Errorf("hook warning record %v, want text %q", r, tt.wantWarnings)
				}
			}
		})
	}
}

func TestGuard_Do_mask(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	type args struct {
		body        string
		targetMasks []string
	}
	// A mask of 20 bytes lifts the read limit to 4116 bytes. The line of stderr loses
	// its middle at the cut, the value of the mask that stdout declares later lies in
	// the lost part and after it.
	mask := "secret-y1" + strings.Repeat("m", 11)
	value := numbered(100)
	splitBody := "printf %s '" + strings.Repeat(mask, 205) + "' >&2\n" +
		"printf %s '" + value[:160] + "' >&2\nsleep 0.2\n" +
		"echo '::mega-doub::mask " + value + "'\nsleep 0.2\n" +
		"printf '%s\\n' '" + value[160:] + "' >&2"
	tests := []struct {
		name       string
		args       args
		wantOutput []string
		wantHidden string
		wantExit   *transport.ExitError
	}{
		{name: "stderr line cut before the mask of a long value", args: args{
			body: splitBody, targetMasks: []string{mask}},
			wantOutput: []string{"stderr " + strings.Repeat("***", 206)},
			wantHidden: value},
		{name: "line cut inside a rune", args: args{
			body: `printf '%04095d\321\217\n' 0`},
			wantOutput: []string{"stdout " + strings.Repeat("0", 4095)}},
		{name: "line cut inside a rune after the masks", args: args{
			body: "echo '::mega-doub::mask " + mask + `'
printf '%s%s%04075d\321\217\n' ` + mask + " " + mask + " 0"},
			wantOutput: []string{"stdout " + strings.Repeat("***", 2) +
				strings.Repeat("0", 4075)}},
		{name: "line cut inside a rune by the line limit", args: args{
			body: `echo '::mega-doub::mask secret-y2'
printf '%s%04092d\321\217\n' secret-y2 0`},
			wantOutput: []string{"stdout ***" + strings.Repeat("0", 4092)}},
		{name: "output and error", args: args{body: `
echo '::mega-doub::mask secret-x1'
echo 'token secret-x1'
echo 'stderr secret-x1' >&2
exit 1`},
			wantOutput: []string{"stdout token ***", "stderr stderr ***"},
			wantExit:   &transport.ExitError{Code: 1, Stderr: "stderr ***\n"}},
		{name: "stderr before the mask", args: args{body: `
echo 'early secret-x1' >&2
sleep 0.2
echo '::mega-doub::mask secret-x1'
echo 'late'
exit 2`},
			wantOutput: []string{"stdout late", "stderr early ***"},
			wantExit:   &transport.ExitError{Code: 2, Stderr: "early ***\n"}},
		{name: "stderr line cut inside a later mask", args: args{body: `
printf '%04089d%s\n' 0 secret-x7value >&2
sleep 0.2
echo '::mega-doub::mask secret-x7value'`},
			wantOutput: []string{"stderr " + strings.Repeat("0", 4089) + "***"}},
		{name: "masks of the target", args: args{body: "echo 'key secret-t1'",
			targetMasks: []string{"secret-t1", ""}},
			wantOutput: []string{"stdout key ***"}},
		{name: "long line", args: args{body: `printf '%05000d\n' 0`},
			wantOutput: []string{"stdout " + strings.Repeat("0", lineLimit)}},
		{name: "mask at the cut", args: args{body: `
echo '::mega-doub::mask secret-x1'
printf '%04090d%s\n' 0 secret-x10123456789`},
			wantOutput: []string{"stdout " + strings.Repeat("0", 4090) + "***012"}},
		{name: "mask start at the cut after many masks", args: args{body: `
echo '::mega-doub::mask secret-x1'
i=0
while [ "$i" -lt 300 ]; do printf secret-x1; i=$((i+1)); done
printf '%01401d%s\n' 0 secret-x1`},
			wantOutput: []string{"stdout " + strings.Repeat("***", 300) +
				strings.Repeat("0", 1401) + "***"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := script(t, tt.args.body)
			log := newRecordLog()
			g, err := NewGuard(append(baseOptions(log), WithTargetMasks(tt.args.targetMasks...),
				WithPre(Hook{Command: []string{path}, RunOn: RunOnLocal}))...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				return nil
			})
			if (err != nil) != (tt.wantExit != nil) {
				t.Fatalf("Do() error = %v, want error %v", err, tt.wantExit != nil)
			}
			var output []string
			for _, r := range log.records(t, "hook output") {
				output = append(output, r["stream"].(string)+" "+r["line"].(string))
			}
			if !slices.Equal(output, tt.wantOutput) {
				t.Errorf("hook output = %q, want %q", output, tt.wantOutput)
			}
			if tt.wantHidden != "" && hasFragment(log.text(), tt.wantHidden) {
				t.Errorf("log %s holds a long fragment of the masked value", log.text())
			}
			if tt.wantExit == nil {
				return
			}
			for _, text := range []string{err.Error(), log.text()} {
				if strings.Contains(text, "secret-x1") {
					t.Errorf("text %q holds the masked value", text)
				}
			}
			var exit *transport.ExitError
			if !errors.As(err, &exit) || exit.Code != tt.wantExit.Code ||
				exit.Stderr != tt.wantExit.Stderr || exit.Path != path {
				t.Errorf("ExitError = %+v, want code %d, stderr %q", exit, tt.wantExit.Code,
					tt.wantExit.Stderr)
			}
		})
	}
}

func TestGuard_Do_retry(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	const attemptBody = `printf '%s\n' "$MEGA_DOUB_ATTEMPT" >> "$1"`
	type args struct {
		body        string
		retries     int
		timeout     time.Duration
		noRetry     bool
		cancelRetry bool
		post        bool
		callTimeout time.Duration
	}
	tests := []struct {
		name         string
		args         args
		wantAttempts []string
		wantLevels   []string
		wantErr      string
		maxElapsed   time.Duration
	}{
		{name: "fails always", args: args{body: "exit 1", retries: 2},
			wantAttempts: []string{"1", "2", "3"}, wantLevels: []string{"WARN", "WARN", "ERROR"},
			wantErr: "exit code 1"},
		{name: "second attempt succeeds",
			args:         args{body: `[ "$MEGA_DOUB_ATTEMPT" -ge 2 ]`, retries: 2},
			wantAttempts: []string{"1", "2"}, wantLevels: []string{"WARN"}},
		{name: "no retries", args: args{body: "exit 1"},
			wantAttempts: []string{"1"}, wantLevels: []string{"ERROR"}, wantErr: "exit code 1"},
		{name: "retries off by the budget",
			args:         args{body: "exit 1", retries: 5, noRetry: true},
			wantAttempts: []string{"1"}, wantLevels: []string{"ERROR"}, wantErr: "exit code 1"},
		{name: "protocol error is retried",
			args:         args{body: "echo '::mega-doub::frobnicate'", retries: 1},
			wantAttempts: []string{"1", "2"}, wantLevels: []string{"WARN", "ERROR"},
			wantErr: "unknown command"},
		{name: "timeout of an attempt",
			args:         args{body: "exec sleep 5", timeout: 100 * time.Millisecond},
			wantAttempts: []string{"1"}, wantLevels: []string{"ERROR"},
			wantErr: "context deadline exceeded", maxElapsed: time.Second},
		// The call ends after 20 ms, in the pause of 190 ms or, on a slow host, in the
		// first attempt: either way without a record. The bound of nine times 20 ms is
		// less than the pause, the longest one the budget of 200 ms allows.
		{name: "call canceled in the pause",
			args: args{body: "exit 1", retries: 2, cancelRetry: true,
				callTimeout: 20 * time.Millisecond},
			wantAttempts: []string{"1"}, wantErr: "pre hook: ",
			maxElapsed: 180 * time.Millisecond},
		{name: "call canceled in the pause of post",
			args: args{body: "exit 1", retries: 2, cancelRetry: true, post: true,
				callTimeout: 20 * time.Millisecond},
			wantAttempts: []string{"1"}, wantErr: "post hook: ",
			maxElapsed: 180 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			h := Hook{Command: []string{script(t, attemptBody+"\n"+tt.args.body), out},
				RunOn: RunOnLocal, Retries: tt.args.retries, Timeout: tt.args.timeout}
			r := fastRetry()
			if tt.args.noRetry {
				r.MaxRetriesTime = -1
			}
			if tt.args.cancelRetry {
				r = retry.Options{MaxRetriesTime: 200 * time.Millisecond,
					BackoffInitial: 190 * time.Millisecond, BackoffStep: 190 * time.Millisecond,
					BackoffStepAttempts: 3, BackoffCap: 190 * time.Millisecond}
			}
			log := newRecordLog()
			phase, opt := PhasePre, WithPre(h)
			if tt.args.post {
				phase, opt = PhasePost, WithPost(h)
			}
			g, err := NewGuard(WithScope(testScope), WithLogger(log.logger), WithRetry(r), opt)
			if err != nil {
				t.Fatal(err)
			}
			// The time starts before the deadline of the call, so the lower bound holds.
			ctx, start := context.Background(), time.Now()
			if tt.args.callTimeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.args.callTimeout)
				defer cancel()
			}
			err = g.Do(ctx, func(context.Context, func(context.Context) error) error {
				return nil
			})
			elapsed := time.Since(start)
			if tt.wantErr == "" && err != nil || tt.wantErr != "" &&
				(err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("Do() error = %v, want %q", err, tt.wantErr)
			}
			got, want := readLines(t, out), tt.wantAttempts
			if tt.args.callTimeout > 0 && len(got) == 0 {
				// The call may end before the first attempt writes its number.
				want = nil
			}
			if !slices.Equal(got, want) {
				t.Errorf("attempts = %v, want %v", got, want)
			}
			records := log.records(t, "hook failed")
			var levels []string
			for i, r := range records {
				levels = append(levels, r["level"].(string))
				if r["attempt"] != float64(i+1) || r["phase"] != phase ||
					r["error"] == "" {
					t.Errorf("hook failed record %v, want attempt %d of %s", r, i+1, phase)
				}
			}
			if !slices.Equal(levels, tt.wantLevels) {
				t.Errorf("levels of hook failed = %v, want %v", levels, tt.wantLevels)
			}
			if least := max(tt.args.timeout, tt.args.callTimeout); elapsed < least {
				t.Errorf("elapsed %v, want at least %v", elapsed, least)
			}
			if tt.maxElapsed > 0 && elapsed > tt.maxElapsed {
				t.Errorf("elapsed %v, want at most %v", elapsed, tt.maxElapsed)
			}
		})
	}
}

func TestGuard_Do_cancelHook(t *testing.T) {
	requirePrograms(t, "sh", "sleep")
	out := outFile(t)
	log := newRecordLog()
	pre := phaseFile(out).hook(t, "exec sleep 5")
	pre.Retries = 2
	g, err := NewGuard(WithScope(testScope), WithLogger(log.logger), WithRetry(fastRetry()),
		WithPre(pre), WithPost(phaseFile(out).hook(t, "")))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err = g.Do(ctx, func(context.Context, func(context.Context) error) error {
		t.Error("work runs, want no work")
		return nil
	})
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Do() error = %v, want context deadline exceeded", err)
	}
	// On a slow host the call may end before pre writes its phase.
	if got := readLines(t, out); !slices.Equal(got, []string{PhasePre, PhasePost}) &&
		!slices.Equal(got, []string{PhasePost}) {
		t.Errorf("phases = %v, want at most one pre and then post", got)
	}
	if got := log.records(t, "hook failed"); len(got) != 0 {
		t.Errorf("hook failed records = %v, want none", got)
	}
	if elapsed < 100*time.Millisecond || elapsed > time.Second {
		t.Errorf("elapsed %v, want from 100ms to 1s", elapsed)
	}
}

func TestGuard_Do_maxFreeze(t *testing.T) {
	requirePrograms(t, "sh")
	const limit = 100 * time.Millisecond
	type args struct {
		maxFreeze time.Duration
		noPre     bool
		work      func(t *testing.T, out string) Work
	}
	waitCancel := func(*testing.T, string) Work {
		return func(ctx context.Context, _ func(context.Context) error) error {
			<-ctx.Done()
			return ctx.Err()
		}
	}
	sleep := func(*testing.T, string) Work {
		return func(context.Context, func(context.Context) error) error {
			time.Sleep(150 * time.Millisecond)
			return nil
		}
	}
	tests := []struct {
		name         string
		args         args
		wantExceeded bool
		wantWindow   bool
		wantPhases   []string
	}{
		{name: "exceeded", args: args{maxFreeze: limit, work: waitCancel},
			wantExceeded: true, wantPhases: []string{PhasePre, PhasePost}},
		{name: "post while work runs", args: args{maxFreeze: limit,
			work: func(t *testing.T, out string) Work {
				return func(context.Context, func(context.Context) error) error {
					time.Sleep(500 * time.Millisecond)
					if got := readLines(t, out); !slices.Equal(got,
						[]string{PhasePre, PhasePost}) {
						t.Errorf("phases while work runs = %v, want pre and post", got)
					}
					return nil
				}
			}}, wantExceeded: true, wantPhases: []string{PhasePre, PhasePost}},
		{name: "negative", args: args{maxFreeze: -1, work: sleep},
			wantWindow: true, wantPhases: []string{PhasePre, PhasePost}},
		{name: "zero", args: args{work: sleep},
			wantWindow: true, wantPhases: []string{PhasePre, PhasePost}},
		{name: "no pre", args: args{maxFreeze: limit, noPre: true, work: sleep},
			wantPhases: []string{PhasePost}},
		{name: "release stops the limit", args: args{maxFreeze: limit,
			work: func(*testing.T, string) Work {
				return func(ctx context.Context, release func(context.Context) error) error {
					if err := release(ctx); err != nil {
						return err
					}
					time.Sleep(150 * time.Millisecond)
					return ctx.Err()
				}
			}}, wantWindow: true, wantPhases: []string{PhasePre, PhasePost}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := outFile(t)
			log := newRecordLog()
			opts := append(baseOptions(log), WithMaxFreeze(tt.args.maxFreeze),
				WithPost(phaseFile(out).hook(t, "")))
			if !tt.args.noPre {
				opts = append(opts, WithPre(phaseFile(out).hook(t, "")))
			}
			g, err := NewGuard(opts...)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			err = g.Do(context.Background(), tt.args.work(t, out))
			elapsed := time.Since(start)
			if got := readLines(t, out); !slices.Equal(got, tt.wantPhases) {
				t.Errorf("phases = %v, want %v", got, tt.wantPhases)
			}
			exceeded := log.records(t, "freeze window exceeded")
			window := log.records(t, "freeze window")
			if !tt.wantExceeded {
				if err != nil || len(exceeded) != 0 {
					t.Errorf("Do() error = %v, exceeded records %v, want none", err, exceeded)
				}
				if got := len(window); got != map[bool]int{true: 1}[tt.wantWindow] {
					t.Errorf("freeze window records = %v, want %v", window, tt.wantWindow)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 100ms") {
				t.Errorf("Do() error = %v, want exceeded max_freeze 100ms", err)
			}
			if len(exceeded) != 1 || len(window) != 0 || exceeded[0]["level"] != "ERROR" ||
				exceeded[0]["max_freeze"] != "100ms" ||
				exceeded[0]["freeze_ms"].(float64) < float64(limit.Milliseconds()) {
				t.Errorf("records %v and %v, want one freeze window exceeded", exceeded,
					window)
			}
			if elapsed < limit || elapsed > time.Second {
				t.Errorf("elapsed %v, want from %v to 1s", elapsed, limit)
			}
		})
	}
}

// stubHook is a hook for a guard whose transport is a captureStub.
func stubHook() Hook {
	return Hook{Command: []string{"stub-hook"}}
}

// stubOptions returns the options of a guard that runs stubHook as pre and post on stub.
func stubOptions(log *recordLog, stub *captureStub) []Option {
	return append(baseOptions(log), WithTargetTransport(stub), WithPre(stubHook()),
		WithPost(stubHook()))
}

func TestGuard_Do_maxFreezeCancelBeforeLog(t *testing.T) {
	const limit = 50 * time.Millisecond
	log := newRecordLog()
	open := make(chan struct{})
	var timedOut, canceled atomic.Bool
	handler := gateHandler{Handler: log.logger.Handler(), msg: "freeze window exceeded",
		open: open, wait: 500 * time.Millisecond, timedOut: &timedOut}
	r := fastRetry()
	r.MaxRetriesTime = -1
	stub := &captureStub{kind: transport.KindSSH}
	g, err := NewGuard(WithScope(testScope), WithLogger(slog.New(handler)), WithRetry(r),
		WithMaxFreeze(limit), WithTargetTransport(stub), WithPre(stubHook()),
		WithPost(stubHook()))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = g.Do(context.Background(), func(ctx context.Context,
		_ func(context.Context) error) error {
		select {
		case <-ctx.Done():
			canceled.Store(true)
			close(open)
		case <-time.After(time.Second):
		}
		return ctx.Err()
	})
	elapsed := time.Since(start)
	if timedOut.Load() || !canceled.Load() {
		t.Errorf("log handler timed out = %v, work canceled = %v, want the work canceled "+
			"while the record waits", timedOut.Load(), canceled.Load())
	}
	if err == nil || !strings.Contains(err.Error(), "exceeded max_freeze 50ms") {
		t.Errorf("Do() error = %v, want exceeded max_freeze 50ms", err)
	}
	if got := log.records(t, "freeze window exceeded"); len(got) != 1 {
		t.Errorf("freeze window exceeded records = %v, want one", got)
	}
	if got := len(stub.commands()); got != 2 {
		t.Errorf("commands = %d, want pre and post", got)
	}
	if elapsed > time.Second {
		t.Errorf("elapsed %v, want at most 1s", elapsed)
	}
}

func TestGuard_Do_maxFreezeSkip(t *testing.T) {
	const limit = 50 * time.Millisecond
	type args struct {
		maxFreeze time.Duration
		result    error
		wait      bool
		postFails bool
	}
	tests := []struct {
		name     string
		args     args
		wantSkip bool
		wantIs   error
		wantErr  []string
	}{
		{name: "skip after the overrun", args: args{maxFreeze: limit,
			result: &source.SkipError{Reason: "empty"}, wait: true},
			wantErr: []string{"skipped: empty", "exceeded max_freeze 50ms"}},
		{name: "skip and error after the overrun", args: args{maxFreeze: limit,
			result: errors.Join(&source.SkipError{Reason: "empty"}, errWork), wait: true},
			wantIs:  errWork,
			wantErr: []string{"skipped: empty", "work failed", "exceeded max_freeze 50ms"}},
		{name: "skip after the overrun and failed post", args: args{maxFreeze: limit,
			result: &source.SkipError{Reason: "empty"}, wait: true, postFails: true},
			wantErr: []string{"skipped: empty", "exceeded max_freeze 50ms", "post hook: "}},
		{name: "skip within the window", args: args{maxFreeze: time.Second,
			result: &source.SkipError{Reason: "empty"}}, wantSkip: true},
		{name: "skip without a limit", args: args{
			result: &source.SkipError{Reason: "empty"}}, wantSkip: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &captureStub{kind: transport.KindSSH}
			if tt.args.postFails {
				stub.errs = map[int]error{1: &transport.ExitError{Path: "stub-hook",
					Code: 4}}
			}
			g, err := NewGuard(append(stubOptions(newRecordLog(), stub),
				WithMaxFreeze(tt.args.maxFreeze))...)
			if err != nil {
				t.Fatal(err)
			}
			err = g.Do(context.Background(), func(ctx context.Context,
				_ func(context.Context) error) error {
				if tt.args.wait {
					<-ctx.Done()
				}
				return tt.args.result
			})
			var skip *source.SkipError
			if isSkip := errors.As(err, &skip); isSkip != tt.wantSkip {
				t.Errorf("Do() error = %v, skip = %v, want skip %v", err, isSkip, tt.wantSkip)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Do() error = %v, want %v", err, tt.wantIs)
			}
			for _, part := range tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), part) {
					t.Errorf("Do() error = %v, want %q in it", err, part)
				}
			}
		})
	}
}

func TestGuard_Do_releaseError(t *testing.T) {
	type args struct {
		wrap func(release error) error
	}
	tests := []struct {
		name   string
		args   args
		wantIs error
	}{
		{name: "result of release", args: args{wrap: func(release error) error {
			return release
		}}},
		{name: "wrapped result of release", args: args{wrap: func(release error) error {
			return fmt.Errorf("work: %w", release)
		}}},
		{name: "joined with an error of work", args: args{wrap: func(release error) error {
			return errors.Join(errWork, release)
		}}, wantIs: errWork},
		{name: "error of work only", args: args{wrap: func(error) error {
			return errWork
		}}, wantIs: errWork},
		{name: "result is dropped", args: args{wrap: func(error) error {
			return nil
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &captureStub{kind: transport.KindSSH, errs: map[int]error{
				1: &transport.ExitError{Path: "stub-hook", Code: 4}}}
			g, err := NewGuard(stubOptions(newRecordLog(), stub)...)
			if err != nil {
				t.Fatal(err)
			}
			var postErr error
			err = g.Do(context.Background(), func(ctx context.Context,
				release func(context.Context) error) error {
				postErr = release(ctx)
				return tt.args.wrap(postErr)
			})
			if postErr == nil {
				t.Fatal("release() error = nil, want the error of post")
			}
			if err == nil || !errors.Is(err, postErr) {
				t.Errorf("Do() error = %v, want %v in it", err, postErr)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Do() error = %v, want %v", err, tt.wantIs)
			}
			if err != nil && strings.Count(err.Error(), postErr.Error()) != 1 {
				t.Errorf("Do() error = %q, want %q once", err, postErr)
			}
		})
	}
}

func TestGuard_Do_window(t *testing.T) {
	const pause = 50 * time.Millisecond
	type args struct {
		pre string
	}
	tests := []struct {
		name       string
		args       args
		wantWindow bool
		wantSkip   bool
		wantWork   bool
	}{
		{name: "window of the work", wantWindow: true, wantWork: true},
		{name: "skip has no window", args: args{pre: "::mega-doub::skip off\n"},
			wantSkip: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := newRecordLog()
			stub := &captureStub{kind: transport.KindSSH,
				output: map[int]string{0: tt.args.pre}}
			g, err := NewGuard(stubOptions(log, stub)...)
			if err != nil {
				t.Fatal(err)
			}
			worked := false
			err = g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				worked = true
				time.Sleep(pause)
				return nil
			})
			var skip *source.SkipError
			if errors.As(err, &skip) != tt.wantSkip || !tt.wantSkip && err != nil {
				t.Errorf("Do() error = %v, want skip %v", err, tt.wantSkip)
			}
			if worked != tt.wantWork {
				t.Errorf("work ran = %v, want %v", worked, tt.wantWork)
			}
			if got := len(stub.commands()); got != 2 {
				t.Errorf("commands = %d, want pre and post", got)
			}
			records := log.records(t, "freeze window")
			if exceeded := log.records(t, "freeze window exceeded"); len(exceeded) != 0 {
				t.Errorf("freeze window exceeded records = %v, want none", exceeded)
			}
			if !tt.wantWindow {
				if len(records) != 0 {
					t.Errorf("freeze window records = %v, want none", records)
				}
				return
			}
			if len(records) != 1 {
				t.Fatalf("freeze window records = %v, want one", records)
			}
			ms, ok := records[0]["freeze_ms"].(float64)
			if !ok || ms != math.Trunc(ms) || ms < float64(pause.Milliseconds()) ||
				ms > 5*float64(time.Second.Milliseconds()) {
				t.Errorf("freeze_ms = %v, want a whole number of at least %d",
					records[0]["freeze_ms"], pause.Milliseconds())
			}
		})
	}
}

func TestGuard_Do_cmd(t *testing.T) {
	t.Setenv("HOOK_TEST_LISTED", "listed")
	t.Setenv("HOOK_TEST_ORDER", "process")
	type args struct {
		kind string
		sudo bool
	}
	tests := []struct {
		name     string
		args     args
		wantList bool
	}{
		{name: "local", args: args{kind: transport.KindLocal}},
		{name: "local with sudo", args: args{kind: transport.KindLocal, sudo: true},
			wantList: true},
		{name: "ssh", args: args{kind: transport.KindSSH}, wantList: true},
		{name: "ssh with sudo", args: args{kind: transport.KindSSH, sudo: true},
			wantList: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &captureStub{kind: tt.args.kind, output: map[int]string{
				0: "::mega-doub::set HOOK_TEST_ORDER=scope\n"}}
			h := stubHook()
			h.Sudo, h.Env = tt.args.sudo, []string{"HOOK_TEST_LISTED", "HOOK_TEST_ORDER"}
			g, err := NewGuard(append(baseOptions(newRecordLog()),
				WithTargetTransport(stub), WithPre(h), WithPost(h),
				WithTargetVars(map[string]string{"HOOK_TEST_ORDER": "target"}))...)
			if err != nil {
				t.Fatal(err)
			}
			if err := g.Do(context.Background(), func(context.Context,
				func(context.Context) error) error {
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			cmds := stub.commands()
			if len(cmds) != 2 {
				t.Fatalf("commands = %d, want pre and post", len(cmds))
			}
			// The value of Env is below the set of the target and that is below the set
			// of the scope, which pre gave only to post.
			wantOrder := []string{"target", "scope"}
			for i, c := range cmds {
				if !c.Control || c.Sudo != tt.args.sudo {
					t.Errorf("command %d has Control %v, Sudo %v, want true, %v", i,
						c.Control, c.Sudo, tt.args.sudo)
				}
				if got, ok := envValue(c.Env, "HOOK_TEST_ORDER"); !ok || got != wantOrder[i] {
					t.Errorf("command %d has HOOK_TEST_ORDER = %q, want %q", i, got,
						wantOrder[i])
				}
				_, listed := envValue(c.Env, "HOOK_TEST_LISTED")
				if listed != tt.wantList {
					t.Errorf("command %d has HOOK_TEST_LISTED = %v, want %v", i, listed,
						tt.wantList)
				}
				if got, ok := envValue(c.Env, "MEGA_DOUB_PHASE"); !ok ||
					got != []string{PhasePre, PhasePost}[i] {
					t.Errorf("command %d has MEGA_DOUB_PHASE = %q, want its phase", i, got)
				}
			}
		})
	}
}
