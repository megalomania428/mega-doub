// cspell:ignore Logv Logvf mongox srv toollog

package mongox

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mongodb/mongo-tools/common/intents"
	toollog "github.com/mongodb/mongo-tools/common/log"
)

// The fields of the parent logger of the tests.
const (
	testTarget = "target-main"
	testSource = "source-mongo"
)

// Lowercasing İ and K changes byte lengths, shifting subsequent search offsets.
const prefixDotted = "İK"

// The fake URIs of the tests, each with a password that no mask knows.
const (
	uriA   = "mongodb://user:fake-pass-a@db.example.invalid:27017/app?w=1" // gitleaks:allow
	uriB   = "mongodb+srv://user:fake-pass-b@db.example.invalid/app"       // gitleaks:allow
	uriC   = "MongoDB://user:fake-pass-c@db.example.invalid/app"
	uriD   = "MONGODB+SRV://user:fake-pass-d@db.example.invalid/app"
	uriE   = "mongodb+Srv://user:fake-pass-e@db.example.invalid"
	uriEnc = "mongodb://user:fake%2D-pass-f%40-x@db.example.invalid/app?" + // gitleaks:allow
		"tlsCertificateKeyFilePassword=fake-key-g&w=1"
	uriNested = "mongodb://user:fake-pass-o@" + uriC                // gitleaks:allow
	uriV      = "mongodb://user:fake-pass-v@db.example.invalid/app" // gitleaks:allow
)

// record is a record of the logger of a test: the fields of its JSON form without the
// time.
type record map[string]string

// newRecord adds the fixed message and level to the expected fields.
func newRecord(level string, fields record) record {
	r := record{"level": level, "msg": "mongo output"}
	maps.Copy(r, fields)
	return r
}

type testLog struct {
	buf            bytes.Buffer
	target, source string
}

// jsonLogger returns a logger with the test log's fields and no time attribute.
func (l *testLog) jsonLogger(level slog.Level) *slog.Logger {
	handler := slog.NewJSONHandler(&l.buf, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	})
	return slog.New(handler).With("target", l.target, "source", l.source)
}

// readRecords returns the records that a logger of jsonLogger wrote to buf.
func readRecords(t *testing.T, buf *bytes.Buffer) []record {
	t.Helper()
	var records []record
	dec := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	for {
		n := len(records) + 1
		token, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("record %d of %q: %v", n, buf.String(), err)
		}
		if token != json.Delim('{') {
			t.Fatalf("record %d: expected object, got %v", n, token)
		}
		r := make(record)
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				t.Fatalf("record %d: %v", n, err)
			}
			name, ok := key.(string)
			if !ok {
				t.Fatalf("record %d: expected key, got %v", n, key)
			}
			if _, exists := r[name]; exists {
				t.Fatalf("record %d: duplicate key %q", n, name)
			}
			value, err := dec.Token()
			if err != nil {
				t.Fatalf("record %d, key %q: %v", n, name, err)
			}
			text, ok := value.(string)
			if !ok {
				t.Fatalf("record %d, key %q: expected string, got %v", n, name, value)
			}
			r[name] = text
		}
		if _, err := dec.Token(); err != nil {
			t.Fatalf("record %d: %v", n, err)
		}
		records = append(records, r)
	}
	return records
}

type recordCheck struct {
	want   []record
	hidden []string
}

func (l *testLog) checkRecords(t *testing.T, check recordCheck) {
	t.Helper()
	got := readRecords(t, &l.buf)
	if !slices.EqualFunc(got, check.want, maps.Equal[record, record]) {
		t.Errorf("records = %q, want %q", got, check.want)
	}
	for _, s := range check.hidden {
		if strings.Contains(l.buf.String(), s) {
			t.Errorf("output %q has %q, want it hidden", l.buf.String(), s)
		}
	}
}

// call is a call of Logv with text, or of Logvf with text as the format if args is set,
// at the verbosity verb.
type call struct {
	verb int
	text string
	args []any
}

// logTo makes the calls on tl.
func logTo(tl *toollog.ToolLogger, calls []call) {
	for _, c := range calls {
		if c.args != nil {
			tl.Logvf(c.verb, c.text, c.args...)
		} else {
			tl.Logv(c.verb, c.text)
		}
	}
}

// verbCalls returns a call of Logv with the text v<verb> and a call of Logvf with the
// text f<verb> for each verb.
func verbCalls(verbs ...int) []call {
	var calls []call
	for _, v := range verbs {
		calls = append(calls,
			call{verb: v, text: "v" + string(rune('0'+v))},
			call{verb: v, text: "f%d", args: []any{v}})
	}
	return calls
}

// beyondDebugHigh is the verbosity above all that mongo-tools has.
const beyondDebugHigh = toollog.DebugHigh + 1

// allLevels are the calls of the four verbosity levels and one above them.
var allLevels = verbCalls(
	toollog.Always, toollog.Info, toollog.DebugLow, toollog.DebugHigh, beyondDebugHigh)

func TestNewLogger(t *testing.T) {
	type args struct {
		level     slog.Level
		nilLogger bool
		opts      []Option
	}
	expected := func(level string) func(string, ...string) record {
		return func(text string, item ...string) record {
			fields := record{"target": testTarget, "source": testSource, "text": text}
			if len(item) > 0 {
				fields["item"] = item[0]
			}
			return newRecord(level, fields)
		}
	}
	info := expected("INFO")
	debug := expected("DEBUG")
	logs := func(texts ...string) []call {
		var calls []call
		for _, text := range texts {
			calls = append(calls, call{verb: toollog.Info, text: text})
		}
		return calls
	}
	tests := []struct {
		name   string
		args   args
		calls  []call
		want   []record
		hidden []string
	}{
		{
			name:  "debug logger takes four levels",
			args:  args{level: slog.LevelDebug},
			calls: allLevels,
			want: []record{
				info("v0"), info("f0"), info("v1"), info("f1"),
				debug("v2"), debug("f2"), debug("v3"), debug("f3"),
			},
		},
		{
			name:  "info logger takes Always and Info",
			args:  args{level: slog.LevelInfo},
			calls: allLevels,
			want:  []record{info("v0"), info("f0"), info("v1"), info("f1")},
		},
		{
			name:  "warn logger takes nothing",
			args:  args{level: slog.LevelWarn},
			calls: allLevels,
		},
		{
			name:  "error logger takes nothing",
			args:  args{level: slog.LevelError},
			calls: allLevels,
		},
		{
			name:  "nil logger takes nothing",
			args:  args{nilLogger: true},
			calls: allLevels,
		},
		{
			name:  "empty message is one record",
			args:  args{level: slog.LevelInfo},
			calls: logs(""),
			want:  []record{info("")},
		},
		{
			name:  "tab after a prefix stays",
			args:  args{level: slog.LevelInfo},
			calls: logs("prefix\tvalue", "\tvalue"),
			want:  []record{info("prefix\tvalue"), info("\tvalue")},
		},
		{
			name:  "inner line breaks stay and the ones at the end go",
			args:  args{level: slog.LevelInfo},
			calls: logs("line one\nline two\r\n\r\n", "\nlead\r", "a\rb\r\n", "\r\n"),
			want:  []record{info("line one\nline two"), info("\nlead"), info("a\rb"), info("")},
		},
		{
			name: "text is not a format",
			args: args{level: slog.LevelInfo},
			calls: []call{
				{verb: toollog.Info, text: "100%s %d"},
				{verb: toollog.Info, text: "%s=%d", args: []any{"n", 3}},
			},
			want: []record{info("100%s %d"), info("n=3")},
		},
		{
			name:  "item is not set",
			args:  args{level: slog.LevelInfo},
			calls: logs("one"),
			want:  []record{info("one")},
		},
		{
			name:  "item is set for every record",
			args:  args{level: slog.LevelInfo, opts: []Option{WithItem("db-one")}},
			calls: logs("one", "two"),
			want:  []record{info("one", "db-one"), info("two", "db-one")},
		},
		{
			name: "item is replaced",
			args: args{
				level: slog.LevelInfo, opts: []Option{WithItem("db-one"), WithItem("db-two")},
			},
			calls: logs("one"),
			want:  []record{info("one", "db-two")},
		},
		{
			name: "item is cleared",
			args: args{
				level: slog.LevelInfo, opts: []Option{WithItem("db-one"), WithItem("")},
			},
			calls: logs("one"),
			want:  []record{info("one")},
		},
		{
			name:  "nil option is skipped",
			args:  args{level: slog.LevelInfo, opts: []Option{nil, WithItem("db-one")}},
			calls: logs("one"),
			want:  []record{info("one", "db-one")},
		},
		{
			name: "empty and repeated masks",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("", "fake-secret-1", "fake-secret-1"), WithMasks("fake-secret-1"),
			}},
			calls:  logs("a fake-secret-1 b fake-secret-1"),
			want:   []record{info("a *** b ***")},
			hidden: []string{"fake-secret-1"},
		},
		{
			name: "overlapping masks give one replacement",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("fake-ab", "ab-fake-cd"),
			}},
			calls:  logs("x fake-ab-fake-cd y"),
			want:   []record{info("x *** y")},
			hidden: []string{"fake-ab", "fake-cd"},
		},
		{
			name: "adjacent masks give one replacement each",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("fake-a-", "fake-b-"),
			}},
			calls: logs("fake-a-fake-b-"),
			want:  []record{info("******")},
		},
		{
			name: "repeated option adds masks",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("fake-one"), WithMasks("fake-two"),
			}},
			calls:  logs("fake-one fake-two"),
			want:   []record{info("*** ***")},
			hidden: []string{"fake-one", "fake-two"},
		},
		{
			name: "changing the source slice does not change the masks",
			args: args{level: slog.LevelInfo, opts: []Option{
				func() Option {
					values := []string{"fake-secret-2"}
					opt := WithMasks(values...)
					values[0] = "fake-other-2"
					return opt
				}(),
			}},
			calls:  logs("fake-secret-2 fake-other-2"),
			want:   []record{info("*** fake-other-2")},
			hidden: []string{"fake-secret-2"},
		},
		{
			name: "masks hide the item",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithItem("db-fake-item"), WithMasks("fake-item"),
			}},
			calls:  logs("text fake-item"),
			want:   []record{info("text ***", "db-***")},
			hidden: []string{"fake-item"},
		},
		{
			name: "password apart and in a URI",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("fake-pass-t"),
			}},
			calls: logs("pw fake-pass-t, uri mongodb://fake-user:fake-pass-t@" +
				"db.example.invalid/app end"),
			want:   []record{info("pw ***, uri *** end")},
			hidden: []string{"fake-pass-t"},
		},
		{
			name:  "both schemes without masks",
			args:  args{level: slog.LevelInfo},
			calls: logs(prefixDotted + uriA + " and " + prefixDotted + uriB),
			want: []record{
				info(prefixDotted + "*** and " + prefixDotted + "***"),
			},
			hidden: []string{"fake-pass-a", "fake-pass-b"},
		},
		{
			name: "mixed case schemes",
			args: args{level: slog.LevelInfo},
			calls: logs(prefixDotted + uriC + " " + prefixDotted + uriD + " " +
				prefixDotted + uriE),
			want: []record{
				info(prefixDotted + "*** " + prefixDotted + "*** " + prefixDotted + "***"),
			},
			hidden: []string{"fake-pass-c", "fake-pass-d", "fake-pass-e"},
		},
		{
			name:   "percent encoding and a secret in a parameter",
			args:   args{level: slog.LevelInfo},
			calls:  logs(prefixDotted + uriEnc + " done"),
			want:   []record{info(prefixDotted + "*** done")},
			hidden: []string{"fake%2D-pass-f%40-x", "fake-key-g"},
		},
		{
			name:   "punctuation stuck to a URI goes with it",
			args:   args{level: slog.LevelInfo},
			calls:  logs(prefixDotted + uriA + `, ("` + uriB + `"), '` + uriC + `'.`),
			want:   []record{info(prefixDotted + `*** ("*** '***`)},
			hidden: []string{"fake-pass-a", "fake-pass-b", "fake-pass-c"},
		},
		{
			name: "white space and the end end a URI",
			args: args{level: slog.LevelInfo},
			calls: logs(prefixDotted + uriA + "\t" + uriB + "\u00a0" + uriC + "\u2003tail\n" +
				uriD + "\r\n"),
			want:   []record{info(prefixDotted + "***\t***\u00a0***\u2003tail\n***")},
			hidden: []string{"fake-pass-a", "fake-pass-b", "fake-pass-c", "fake-pass-d"},
		},
		{
			name:  "scheme without a rest",
			args:  args{level: slog.LevelInfo},
			calls: logs(prefixDotted+"mongodb:// and MongoDB+SRV:// x", "end mongodb://"),
			want:  []record{info(prefixDotted + "*** and *** x"), info("end ***")},
		},
		{
			name:   "scheme inside a URI",
			args:   args{level: slog.LevelInfo},
			calls:  logs(uriNested + " end"),
			want:   []record{info("*** end")},
			hidden: []string{"fake-pass-o", "fake-pass-c"},
		},
		{
			name:   "repeated URI",
			args:   args{level: slog.LevelInfo},
			calls:  logs(uriA + " " + uriA),
			want:   []record{info("*** ***")},
			hidden: []string{"fake-pass-a"},
		},
		{
			name: "URI in the item",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithItem(prefixDotted + uriD + ",db"),
			}},
			calls:  logs("plain"),
			want:   []record{info("plain", prefixDotted+"***")},
			hidden: []string{"fake-pass-d"},
		},
		{
			name: "URIs in the text and in the item",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithItem(prefixDotted + uriD + "\u2003" + prefixDotted + uriEnc),
			}},
			calls: logs(prefixDotted + uriC + "\u00a0" + prefixDotted + uriEnc + "\t" + uriB),
			want: []record{info(prefixDotted+"***\u00a0"+prefixDotted+"***\t***",
				prefixDotted+"***\u2003"+prefixDotted+"***")},
			hidden: []string{"fake-pass-b", "fake-pass-c", "fake-pass-d",
				"fake%2D-pass-f%40-x", "fake-key-g"},
		},
		{
			name: "findings of the item stay out of the text",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithItem(uriA),
			}},
			calls: logs("ref fake-pass-a"),
			want:  []record{info("ref fake-pass-a", "***")},
		},
		{
			name: "findings of the text stay out of the item",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithItem("db-fake-pass-a"),
			}},
			calls: logs(uriA),
			want:  []record{info("***", "db-fake-pass-a")},
		},
		{
			name:  "findings stay out of the next record",
			args:  args{level: slog.LevelInfo},
			calls: logs("first "+uriA, "second fake-pass-a"),
			want:  []record{info("first ***"), info("second fake-pass-a")},
		},
		{
			name: "mask on a part of the scheme",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("db://", "mongodb+"),
			}},
			calls:  logs("see " + uriA + " and " + uriB + " end"),
			want:   []record{info("see *** and *** end")},
			hidden: []string{"fake-pass-a", "fake-pass-b"},
		},
		{
			name: "mask across the start of a URI",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("see mongo"),
			}},
			calls:  logs("x see " + uriA + " end"),
			want:   []record{info("x *** end")},
			hidden: []string{"fake-pass-a", "see mongo"},
		},
		{
			name: "mask across the end of a URI and a line break",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("app\nnext"),
			}},
			calls:  logs(uriV + "\nnext tail"),
			want:   []record{info("*** tail")},
			hidden: []string{"fake-pass-v", "next"},
		},
		{
			name: "mask takes the line break at the end",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithMasks("fake-w\r\n"),
			}},
			calls:  logs("line fake-w\r\n"),
			want:   []record{info("line ***")},
			hidden: []string{"fake-w"},
		},
		{
			name: "mask with a line break inside",
			args: args{level: slog.LevelInfo, opts: []Option{
				WithItem("db-fake\nsecret-x"), WithMasks("fake\nsecret-x"),
			}},
			calls:  logs("a fake\nsecret-x b"),
			want:   []record{info("a *** b", "db-***")},
			hidden: []string{"secret-x"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := testLog{target: testTarget, source: testSource}
			var logger *slog.Logger
			if !tt.args.nilLogger {
				logger = log.jsonLogger(tt.args.level)
			}
			got := NewLogger(logger, tt.args.opts...)
			if got == nil {
				t.Fatal("NewLogger() = nil, want a logger")
			}
			logTo(got, tt.calls)
			log.checkRecords(t, recordCheck{want: tt.want, hidden: tt.hidden})
		})
	}
}

// The verbosity of the logger comes from the levels that the slog logger takes and
// stops the calls before the sink: a sink that the test sets counts them.
func TestNewLogger_verbosity(t *testing.T) {
	tests := []struct {
		name      string
		level     slog.Level
		nilLogger bool
		max       int
	}{
		{name: "debug", level: slog.LevelDebug, max: toollog.DebugHigh},
		{name: "info", level: slog.LevelInfo, max: toollog.Info},
		{name: "warn", level: slog.LevelWarn, max: -1},
		{name: "error", level: slog.LevelError, max: -1},
		{name: "nil logger", nilLogger: true, max: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := testLog{target: testTarget, source: testSource}
			var logger *slog.Logger
			if !tt.nilLogger {
				logger = log.jsonLogger(tt.level)
			}
			got := NewLogger(logger)
			if got == nil {
				t.Fatal("NewLogger() = nil, want a logger")
			}
			var verbs []int
			got.SetGravesSink(func(minVerb int, _ string) {
				verbs = append(verbs, minVerb)
			})
			var want []int
			for v := toollog.Always; v <= beyondDebugHigh; v++ {
				got.Logv(v, "text")
				got.Logvf(v, "%s", "text")
				if v <= tt.max {
					want = append(want, v, v)
				}
			}
			if !slices.Equal(verbs, want) {
				t.Errorf("verbs at the sink = %v, want %v", verbs, want)
			}
			if log.buf.Len() != 0 {
				t.Errorf("output = %q, want none: the sink is replaced", log.buf.String())
			}
		})
	}
}

// Two instances with their loggers made at once, one shared option and their own masks,
// items and parents, write each its own records with its own secrets hidden only.
func TestNewLogger_isolation(t *testing.T) {
	type side struct {
		target, source, item, own string
		intent                    *intents.Intent
		text, wantItem            string
		foreign                   []string
		log                       testLog
	}
	sides := []*side{
		{
			target: "target-one", source: "source-one", item: "item1-fake-one",
			own:      "fake-one",
			intent:   &intents.Intent{DB: "open1-fake-one", C: "col-fake-two-fake-shared"},
			text:     "enqueued collection `open1-***.col-fake-two-***`",
			wantItem: "item1-***",
			foreign:  []string{"target-two", "source-two", "item2", "open2", "col-fake-one"},
		},
		{
			target: "target-two", source: "source-two", item: "item2-fake-two",
			own:      "fake-two",
			intent:   &intents.Intent{DB: "open2-fake-two", C: "col-fake-one-fake-shared"},
			text:     "enqueued collection `open2-***.col-fake-one-***`",
			wantItem: "item2-***",
			foreign:  []string{"target-one", "source-one", "item1", "open1", "col-fake-two"},
		},
	}
	shared := WithMasks("fake-shared")
	start := make(chan struct{})
	readyToPut := make(chan struct{})
	var ready, wg sync.WaitGroup
	ready.Add(len(sides))
	for _, s := range sides {
		wg.Go(func() {
			<-start
			s.log.target, s.log.source = s.target, s.source
			logger := s.log.jsonLogger(slog.LevelDebug)
			m := intents.NewIntentManager()
			m.GravesLog = NewLogger(logger, shared, WithMasks(s.own), WithItem(s.item))
			ready.Done()
			<-readyToPut
			m.Put(s.intent)
		})
	}
	close(start)
	ready.Wait()
	close(readyToPut)
	wg.Wait()
	for _, s := range sides {
		t.Run(s.target, func(t *testing.T) {
			want := []record{
				newRecord("DEBUG", record{
					"target": s.target, "source": s.source, "text": s.text, "item": s.wantItem,
				}),
			}
			s.log.checkRecords(t, recordCheck{
				want: want, hidden: append([]string{s.own, "fake-shared"}, s.foreign...),
			})
		})
	}
}
