//go:build integration && linux

package integration

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// portList returns the option that makes the candidate ports of one call come from
// ports in this order, and the last port again and again after them.
func portList(ports ...int) loopbackPortOption {
	next := 0
	return withPortSource(func() int {
		port := ports[min(next, len(ports)-1)]
		next++
		return port
	})
}

// busyStart returns the error of podman run for the busy port of the attempt n, with
// the text of pasta.
func busyStart(n int) error {
	return fmt.Errorf("podman run c: exit status 126: Error: pasta failed with exit "+
		"code 1:\nFailed to bind port 4100%d (Address already in use) for option "+
		"'-t 127.0.0.1/4100%[1]d-4100%[1]d:5432'", n)
}

// minRemovalPause is independent of loopbackPortPause, so that a shorter pause fails.
const minRemovalPause = time.Second

func Test_runOnLoopbackPort(t *testing.T) {
	type args struct {
		starts   []error
		removals []error
		opts     []loopbackPortOption
	}
	tests := []struct {
		name         string
		args         args
		wantErr      []string
		wantEvents   []string
		freePorts    bool
		wantEndPause bool
	}{
		{
			name: "busy first and second port, third start succeeds",
			args: args{
				starts: []error{busyStart(1), busyStart(2), nil},
				opts:   []loopbackPortOption{portList(41001, 41002, 41003)},
			},
			wantEvents: []string{"run 41001", "rm 41001", "run 41002", "rm 41002",
				"run 41003"},
		},
		{
			name: "busy ports of the OS, third start succeeds",
			args: args{
				starts: []error{busyStart(1), busyStart(2), nil},
			},
			wantEvents: []string{"run", "rm", "run", "rm", "run"},
			freePorts:  true,
		},
		{
			name: "busy port offered again is skipped",
			args: args{
				starts: []error{busyStart(1), nil},
				opts:   []loopbackPortOption{portList(41001, 41001, 41001, 41002)},
			},
			wantEvents: []string{"run 41001", "rm 41001", "run 41002"},
		},
		{
			name: "five busy ports",
			args: args{
				starts: []error{busyStart(1), busyStart(2), busyStart(3), busyStart(4),
					busyStart(5)},
				opts: []loopbackPortOption{portList(41001, 41002, 41003, 41004, 41005,
					41006)},
			},
			wantErr: []string{"5 attempts", "41005", "Failed to bind port 41005"},
			wantEvents: []string{"run 41001", "rm 41001", "run 41002", "rm 41002",
				"run 41003", "rm 41003", "run 41004", "rm 41004", "run 41005"},
		},
		{
			name: "other error",
			args: args{
				starts: []error{errors.New("podman run c: exit status 125: Error: " +
					"initializing source docker://mirror.gcr.io/library/mongo:7.0: " +
					"manifest unknown")},
				opts: []loopbackPortOption{portList(41001, 41002)},
			},
			wantErr:    []string{"manifest unknown"},
			wantEvents: []string{"run 41001"},
		},
		{
			name: "container name in use",
			args: args{
				starts: []error{errors.New("podman run c: exit status 125: Error: " +
					"creating container storage: the container name " +
					`"mega-doub-it-mongo7.0-k3x9q2m7ab" is already in use by ` +
					"4b8e1f0a. You have to remove that container to be able to reuse " +
					"that name: that name is already in use")},
				opts: []loopbackPortOption{portList(41001, 41002)},
			},
			wantErr:    []string{"the container name", "is already in use by"},
			wantEvents: []string{"run 41001"},
		},
		{
			name: "excluded port offered several times, then an allowed one",
			args: args{
				opts: []loopbackPortOption{withExcludedPort(41000),
					portList(41000, 41000, 41000, 41001)},
			},
			wantEvents: []string{"run 41001"},
		},
		{
			name: "allowed port is the 32nd candidate",
			args: args{
				opts: []loopbackPortOption{withExcludedPort(41000),
					portList(append(slices.Repeat([]int{41000}, 31), 41001)...)},
			},
			wantEvents: []string{"run 41001"},
		},
		{
			name: "no allowed port among 32 candidates",
			args: args{
				opts: []loopbackPortOption{withExcludedPort(41000), portList(41000)},
			},
			wantErr: []string{"attempt 1", "32 candidate", "excluded port 41000"},
		},
		{
			name: "no allowed port after a busy one",
			args: args{
				starts: []error{busyStart(1)},
				opts:   []loopbackPortOption{portList(41001)},
			},
			wantErr:      []string{"attempt 2", "32 candidate", "busy ports [41001]"},
			wantEvents:   []string{"run 41001", "rm 41001"},
			wantEndPause: true,
		},
		{
			name: "removal after a busy port fails",
			args: args{
				starts:   []error{busyStart(1), nil},
				removals: []error{errors.New("storage is locked")},
				opts:     []loopbackPortOption{portList(41001, 41002)},
			},
			wantErr:    []string{"Failed to bind port 41001", "storage is locked"},
			wantEvents: []string{"run 41001", "rm 41001"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			type event struct {
				what string
				port int
				at   time.Time
			}
			var events []event
			starts, removals := 0, 0
			run := func(port int) (func() error, error) {
				events = append(events, event{"run", port, time.Now()})
				var err error
				if starts < len(tt.args.starts) {
					err = tt.args.starts[starts]
				}
				starts++
				return func() error {
					events = append(events, event{"rm", port, time.Now()})
					var rmErr error
					if removals < len(tt.args.removals) {
						rmErr = tt.args.removals[removals]
					}
					removals++
					return rmErr
				}, err
			}
			err := runOnLoopbackPort(t, run, tt.args.opts...)
			end := time.Now()
			if len(tt.wantErr) == 0 && err != nil {
				t.Errorf("runOnLoopbackPort() error = %v, want none", err)
			}
			for _, want := range tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("runOnLoopbackPort() error = %v, want %q", err, want)
				}
			}
			var got []string
			ran := map[int]bool{}
			for i, e := range events {
				line := e.what
				if !tt.freePorts {
					line = fmt.Sprintf("%s %d", e.what, e.port)
				}
				got = append(got, line)
				switch {
				case e.what == "run" && ran[e.port]:
					t.Errorf("port %d is used twice in %v", e.port, got)
				case e.what == "run":
					ran[e.port] = true
				case events[i-1].port != e.port:
					t.Errorf("removal on port %d after the start on port %d", e.port,
						events[i-1].port)
				}
				if e.what == "run" && i > 0 && events[i-1].what == "rm" {
					if pause := e.at.Sub(events[i-1].at); pause < minRemovalPause {
						t.Errorf("pause before the start on port %d is %s, want at least %s",
							e.port, pause, minRemovalPause)
					}
				}
			}
			if !slices.Equal(got, tt.wantEvents) {
				t.Errorf("events = %q, want %q", got, tt.wantEvents)
			}
			if len(events) == 0 {
				return
			}
			tail := end.Sub(events[len(events)-1].at)
			if tt.wantEndPause && tail < minRemovalPause {
				t.Errorf("pause after the last event is %s, want at least %s", tail,
					minRemovalPause)
			}
		})
	}
}

func Test_portBusy(t *testing.T) {
	type args struct {
		err error
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "published port taken",
			args: args{err: errors.New("podman run c: exit status 126: Error: pasta " +
				"failed with exit code 1:\nFailed to bind port 39891 (Address already " +
				"in use) for option '-t 127.0.0.1/39891-39891:39891-39891'")},
			want: true,
		},
		{
			name: "other case",
			args: args{err: errors.New("podman run c: ADDRESS ALREADY IN USE")},
			want: true,
		},
		{
			name: "missing image",
			args: args{err: errors.New("podman run c: exit status 125: Error: " +
				"initializing source docker://mirror.gcr.io/library/mongo:7.0: manifest unknown")},
		},
		{
			name: "empty text",
			args: args{err: errors.New("")},
		},
		{
			name: "no error",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := portBusy(tt.args.err); got != tt.want {
				t.Errorf("portBusy() = %v, want %v", got, tt.want)
			}
		})
	}
}
