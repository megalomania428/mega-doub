// cspell:ignore Logv mongox toollog

package mongox

import (
	"bytes"
	"log/slog"
	"os"
	"testing"

	toollog "github.com/mongodb/mongo-tools/common/log"
)

// message is a message of the global logger of mongo-tools with its level.
type message struct {
	level int
	text  string
}

// levelMessages has a message of each level of mongo-tools.
var levelMessages = []message{
	{level: toollog.Always, text: "always"},
	{level: toollog.Info, text: "info"},
	{level: toollog.DebugLow, text: "debug-low"},
	{level: toollog.DebugHigh, text: "debug-high"},
}

// infoRecords are the records of levelMessages at a logger that takes info records.
const infoRecords = "level=INFO msg=\"mongo output\" text=always\n" +
	"level=INFO msg=\"mongo output\" text=info\n"

// textLogger returns a logger at level that writes its records to buf as text without
// the time.
func textLogger(buf *bytes.Buffer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
}

// resetGlobal gives the global logger of mongo-tools its writer and verbosity of the
// start of the process back at the end of the test.
func resetGlobal(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		toollog.SetWriter(os.Stderr)
		toollog.SetVerbosity(nil)
	})
}

func Test_configure(t *testing.T) {
	tests := []struct {
		name     string
		level    slog.Level
		messages []message
		want     string
		verbose  bool
	}{
		{
			name:     "info logger takes Always and Info",
			level:    slog.LevelInfo,
			messages: levelMessages,
			want:     infoRecords,
			verbose:  true,
		},
		{
			name:     "debug logger takes Always and Info at info",
			level:    slog.LevelDebug,
			messages: levelMessages,
			want:     infoRecords,
			verbose:  true,
		},
		{
			name:     "warn logger takes nothing",
			level:    slog.LevelWarn,
			messages: levelMessages,
			want:     "",
			verbose:  false,
		},
		{
			name:     "message of several lines is one record",
			level:    slog.LevelInfo,
			messages: []message{{level: toollog.Always, text: "line one\nline two\n"}},
			want:     "level=INFO msg=\"mongo output\" text=\"line one\\nline two\"\n",
			verbose:  true,
		},
		{
			name:     "tab in the message stays",
			level:    slog.LevelInfo,
			messages: []message{{level: toollog.Info, text: "name\tvalue"}},
			want:     "level=INFO msg=\"mongo output\" text=\"name\\tvalue\"\n",
			verbose:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetGlobal(t)
			var buf bytes.Buffer
			configure(textLogger(&buf, tt.level))
			for _, m := range tt.messages {
				toollog.Logv(m.level, m.text)
			}
			if got := buf.String(); got != tt.want {
				t.Errorf("records = %q, want %q", got, tt.want)
			}
			for _, level := range []int{toollog.Always, toollog.Info} {
				if got := toollog.IsInVerbosity(level); got != tt.verbose {
					t.Errorf("IsInVerbosity(%d) = %v, want %v", level, got, tt.verbose)
				}
			}
		})
	}
}

// A nil logger makes the global logger of mongo-tools quiet.
func Test_configureNil(t *testing.T) {
	resetGlobal(t)
	configure(nil)
	if toollog.IsInVerbosity(toollog.Always) {
		t.Error("IsInVerbosity(Always) = true after configure(nil), want false")
	}
	toollog.Logv(toollog.Always, "probe")
}

// Only the first call of Configure takes effect. The child makes the calls: the first
// call spends the once of Configure for the whole test binary.
func TestConfigure(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		runConfigureChild(t)
		return
	}
	runChild(t, t.Name(), t.TempDir())
}

// runConfigureChild calls Configure twice in the child.
func runConfigureChild(t *testing.T) {
	var first, second bytes.Buffer
	Configure(textLogger(&first, slog.LevelInfo))
	Configure(textLogger(&second, slog.LevelDebug))
	toollog.Logv(toollog.Always, "probe")
	want := "level=INFO msg=\"mongo output\" text=probe\n"
	if got := first.String(); got != want {
		t.Errorf("records of the first logger = %q, want %q", got, want)
	}
	if got := second.String(); got != "" {
		t.Errorf("records of the second logger = %q, want none", got)
	}
}
