package hook

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func Test_attempt_hold(t *testing.T) {
	type fields struct {
		holdLimit int
	}
	type args struct {
		lines     []string
		maskAfter string
	}
	tests := []struct {
		name       string
		fields     fields
		args       args
		wantBefore []string
		wantAfter  []string
	}{
		{name: "under the limit", fields: fields{holdLimit: 6},
			args:      args{lines: []string{"e1", "e2"}},
			wantAfter: []string{"e1", "e2"}},
		{name: "over the limit", fields: fields{holdLimit: 6},
			args:       args{lines: []string{"e1", "e2", "e3"}},
			wantBefore: []string{"e1"}, wantAfter: []string{"e1", "e2", "e3"}},
		{name: "empty lines", fields: fields{holdLimit: 6},
			args:       args{lines: []string{"", "", "", "", "", "", ""}},
			wantBefore: []string{""}, wantAfter: []string{"", "", "", "", "", "", ""}},
		{name: "masks of the end", fields: fields{holdLimit: 6},
			args:       args{lines: []string{"a s3", "b s3"}, maskAfter: "s3"},
			wantBefore: []string{"a s3"}, wantAfter: []string{"a s3", "b ***"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := newRecordLog()
			g, err := NewGuard(baseOptions(log)...)
			if err != nil {
				t.Fatal(err)
			}
			g.holdLimit = tt.fields.holdLimit
			a := g.newAttempt(call{hook: &Hook{}, phase: PhasePre}, 1)
			lines := func() []string {
				var got []string
				for _, r := range log.records(t, "hook output") {
					if r["stream"] != streamStderr {
						t.Errorf("hook output record %v, want stderr", r)
					}
					got = append(got, r["line"].(string))
				}
				return got
			}
			for _, line := range tt.args.lines {
				a.hold(outLine{text: line})
			}
			if got := lines(); !slices.Equal(got, tt.wantBefore) {
				t.Errorf("lines before the end = %q, want %q", got, tt.wantBefore)
			}
			if tt.args.maskAfter != "" {
				g.addMask(tt.args.maskAfter)
			}
			a.writeHeld()
			if got := lines(); !slices.Equal(got, tt.wantAfter) {
				t.Errorf("lines after the end = %q, want %q", got, tt.wantAfter)
			}
		})
	}
}

func Test_lineWriter_Write(t *testing.T) {
	type args struct {
		stream string
	}
	// The mask of the target is 20 bytes, so the read limit is 4116 bytes at first.
	mask := "secret-y1" + strings.Repeat("m", 11)
	value := numbered(100)
	tests := []struct {
		name string
		args args
	}{
		{name: "stdout", args: args{stream: streamStdout}},
		{name: "stderr", args: args{stream: streamStderr}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := newRecordLog()
			g, err := NewGuard(append(baseOptions(log), WithTargetMasks(mask))...)
			if err != nil {
				t.Fatal(err)
			}
			a := g.newAttempt(call{hook: &Hook{}, phase: PhasePre}, 1)
			w := &lineWriter{attempt: a, stream: tt.args.stream}
			// The line is cut inside the first part of the value; the mask of the whole
			// value comes later and raises the read limit.
			for _, chunk := range []string{strings.Repeat(mask, 205), value[:160]} {
				_, _ = w.Write([]byte(chunk))
			}
			g.addMask(value)
			_, _ = w.Write([]byte(value[160:] + "\nnext\n"))
			w.finish()
			a.writeHeld()
			var got []string
			for _, r := range log.records(t, "hook output") {
				if r["stream"] != tt.args.stream {
					t.Errorf("hook output record %v, want stream %s", r, tt.args.stream)
				}
				got = append(got, r["line"].(string))
			}
			want := []string{strings.Repeat("***", 206), "next"}
			if !slices.Equal(got, want) {
				t.Errorf("lines = %q, want %q", got, want)
			}
			if hasFragment(log.text(), value) {
				t.Errorf("log %s holds a long fragment of the masked value", log.text())
			}
		})
	}
}

func Test_lineWriter_Write_lineBreak(t *testing.T) {
	type args struct {
		chunks []string
	}
	command := commandPrefix + commandWarn + " "
	limit := strings.Repeat("w", lineLimit-len(command))
	tests := []struct {
		name         string
		args         args
		wantWarnings []string
		wantErr      string
		wantOutput   []string
	}{
		{name: "limit with LF", args: args{chunks: []string{command + limit + "\n"}},
			wantWarnings: []string{limit}},
		{name: "limit with CRLF", args: args{chunks: []string{command + limit + "\r\n"}},
			wantWarnings: []string{limit}},
		{name: "limit with CR apart", args: args{chunks: []string{command + limit, "\r",
			"\n"}}, wantWarnings: []string{limit}},
		{name: "limit with CR and LF apart", args: args{chunks: []string{command + limit +
			"\r", "\n"}}, wantWarnings: []string{limit}},
		{name: "limit with CR at the end", args: args{chunks: []string{command + limit +
			"\r"}}, wantWarnings: []string{limit}},
		{name: "over the limit with LF", args: args{chunks: []string{command + limit + "w\n"}},
			wantErr: "line is longer than 4096 bytes"},
		{name: "over the limit with CRLF", args: args{chunks: []string{command + limit +
			"w\r\n"}}, wantErr: "line is longer than 4096 bytes"},
		{name: "over the limit with CR apart", args: args{chunks: []string{command + limit +
			"w", "\r", "\n"}}, wantErr: "line is longer than 4096 bytes"},
		{name: "over the limit with CR inside", args: args{chunks: []string{command + limit +
			"\rw\r\n"}}, wantErr: "line is longer than 4096 bytes"},
		{name: "second carriage return stays", args: args{chunks: []string{"a\r", "\r\n"}},
			wantOutput: []string{"a\r"}},
		{name: "carriage return before more data stays", args: args{chunks: []string{"a\r",
			"b\n"}}, wantOutput: []string{"a\rb"}},
		{name: "empty line with CRLF", args: args{chunks: []string{"\r\n"}},
			wantOutput: []string{""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := newRecordLog()
			g, err := NewGuard(baseOptions(log)...)
			if err != nil {
				t.Fatal(err)
			}
			a := g.newAttempt(call{hook: &Hook{}, phase: PhasePre}, 1)
			w := &lineWriter{attempt: a, stream: streamStdout}
			for _, chunk := range tt.args.chunks {
				_, _ = w.Write([]byte(chunk))
			}
			w.finish()
			if got := g.Warnings(); !slices.Equal(got, tt.wantWarnings) {
				t.Errorf("warnings = %q, want %q", got, tt.wantWarnings)
			}
			switch {
			case tt.wantErr == "" && a.protoErr != nil:
				t.Errorf("protocol error = %v, want none", a.protoErr)
			case tt.wantErr != "" && (a.protoErr == nil ||
				!strings.Contains(a.protoErr.Error(), tt.wantErr)):
				t.Errorf("protocol error = %v, want %q in it", a.protoErr, tt.wantErr)
			}
			var got []string
			for _, r := range log.records(t, "hook output") {
				got = append(got, r["line"].(string))
			}
			if !slices.Equal(got, tt.wantOutput) {
				t.Errorf("lines = %q, want %q", got, tt.wantOutput)
			}
		})
	}
}

func Test_attempt_command(t *testing.T) {
	type args struct {
		name  string
		phase string
	}
	// The commands of the decision about the protocol and the phases that take them.
	allowed := map[string][]string{
		commandSet:        {PhasePre, PhaseRenew},
		commandMask:       {PhasePre, PhaseRenew, PhasePost, PhaseRecovery},
		commandWarn:       {PhasePre, PhaseRenew, PhasePost, PhaseRecovery},
		commandSkip:       {PhasePre},
		commandRenewEvery: {PhasePre},
	}
	arguments := map[string]string{commandSet: "A=1", commandMask: "secret-y3",
		commandWarn: "low", commandSkip: "off", commandRenewEvery: "1m"}
	if len(commandPhases) != len(allowed) {
		t.Errorf("commandPhases = %v, want the commands %v", commandPhases, allowed)
	}
	for _, name := range slices.Sorted(maps.Keys(allowed)) {
		for _, phase := range []string{PhasePre, PhaseRenew, PhasePost, PhaseRecovery} {
			tt := struct {
				name string
				args args
				want bool
			}{name: name + " in " + phase, args: args{name: name, phase: phase},
				want: slices.Contains(allowed[name], phase)}
			t.Run(tt.name, func(t *testing.T) {
				g, err := NewGuard(baseOptions(newRecordLog())...)
				if err != nil {
					t.Fatal(err)
				}
				a := g.newAttempt(call{hook: &Hook{}, phase: tt.args.phase}, 1)
				a.command(commandPrefix+tt.args.name+" "+arguments[tt.args.name], false)
				wantErr := "not allowed in phase " + tt.args.phase
				switch {
				case tt.want && a.protoErr != nil:
					t.Errorf("protocol error = %v, want none", a.protoErr)
				case !tt.want && (a.protoErr == nil ||
					!strings.Contains(a.protoErr.Error(), wantErr)):
					t.Errorf("protocol error = %v, want %q in it", a.protoErr, wantErr)
				}
			})
		}
	}
}
