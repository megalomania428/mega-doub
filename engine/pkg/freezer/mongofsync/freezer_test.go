// cspell:ignore fsynclock mongoconn mongofsync

package mongofsync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
	"github.com/megalomania428/mega-doub/pkg/secret"
	"github.com/megalomania428/mega-doub/pkg/transport"
)

// codeError is an error of a command that the server answered with the code.
type codeError struct {
	code int32
}

func (e codeError) Error() string {
	return "server error"
}

// errLostReply is the error of a command whose reply did not come.
var errLostReply = errors.New("connection closed")

// stubCommandCode is commandCode of the tests: the code of a codeError.
func stubCommandCode(err error) (int32, bool) {
	var e codeError
	if errors.As(err, &e) {
		return e.code, true
	}
	return 0, false
}

// answer is the answer of a command: the reply, decoded into the result, or the error.
type answer struct {
	reply bson.D
	err   error
}

// Answers of the commands.
var (
	lockedOnce   = answer{reply: bson.D{{Key: "lockCount", Value: int64(1)}}}
	lockedTwice  = answer{reply: bson.D{{Key: "lockCount", Value: int64(2)}}}
	unlocked     = answer{reply: bson.D{{Key: "lockCount", Value: int64(0)}}}
	shownLocked  = answer{reply: bson.D{{Key: "fsyncLock", Value: true}}}
	shownFree    = answer{reply: bson.D{{Key: "inprog", Value: bson.A{}}}}
	notLocked    = answer{err: codeError{code: codeIllegalOperation}}
	lockTimedOut = answer{err: codeError{code: codeLockTimeout}}
	unauthorized = answer{err: codeError{code: 13}}
	interrupted  = answer{err: codeError{code: 11601}}
	maxTimeOut   = answer{err: codeError{code: 50}}
	lost         = answer{err: errLostReply}
)

// wantLock is the command of fsyncLock that the provider must send, with its values.
var wantLock = bson.D{{Key: "fsync", Value: 1}, {Key: "lock", Value: true},
	{Key: "forBackup", Value: true}}

// stubServer is a server of the tests: it writes every call to the journal of its
// stand and answers a command, by its keys joined with spaces, with the next answer of
// its list, the last one again when the list ends. A fsyncLock with other values than
// wantLock is an error. Version returns version, 8.0.4 when empty, after onVersion.
type stubServer struct {
	stand      *stand
	version    string
	onVersion  func()
	versionErr error
	answers    map[string][]answer
}

func (s *stubServer) Version(ctx context.Context) (string, error) {
	s.stand.note(ctx, "version")
	if s.onVersion != nil {
		s.onVersion()
	}
	if s.version == "" {
		return "8.0.4", s.versionErr
	}
	return s.version, s.versionErr
}

func (s *stubServer) RunAdmin(ctx context.Context, cmd bson.D, out any) error {
	keys := make([]string, 0, len(cmd))
	for _, e := range cmd {
		keys = append(keys, e.Key)
	}
	name := strings.Join(keys, " ")
	s.stand.note(ctx, name)
	if name == lockName && !reflect.DeepEqual(cmd, wantLock) {
		return errors.New("fsyncLock sent as " + fmt.Sprint(cmd))
	}
	list := s.answers[name]
	if len(list) == 0 {
		return errors.New("no answer for " + name)
	}
	a := list[0]
	if len(list) > 1 {
		s.answers[name] = list[1:]
	}
	if a.err != nil {
		return a.err
	}
	data, err := bson.Marshal(a.reply)
	if err != nil {
		return err
	}
	return bson.Unmarshal(data, out)
}

func (s *stubServer) Close(ctx context.Context) error {
	s.stand.note(ctx, "close")
	return nil
}

// stand opens its servers in order and keeps the journal of the calls: the name of
// the call, with " canceled" when its context has ended.
type stand struct {
	mu      sync.Mutex
	journal []string
	servers []*stubServer
	openErr error
}

// note writes the call name under ctx to the journal.
func (s *stand) note(ctx context.Context, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		name += " canceled"
	}
	s.journal = append(s.journal, name)
}

// open is the opener of the stand: the error of the stand or its next server.
func (s *stand) open(ctx context.Context) (server, error) {
	s.note(ctx, "open")
	if s.openErr != nil {
		return nil, s.openErr
	}
	if len(s.servers) == 0 {
		return nil, errors.New("no server left")
	}
	srv := s.servers[0]
	s.servers = s.servers[1:]
	return srv, nil
}

// calls returns the journal and empties it.
func (s *stand) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	got := s.journal
	s.journal = nil
	return got
}

// newStand returns a stand of servers with the answers, one map per server.
func newStand(answers ...map[string][]answer) *stand {
	s := &stand{}
	for _, a := range answers {
		s.servers = append(s.servers, &stubServer{stand: s, answers: a})
	}
	return s
}

// useStubCodes makes commandCode read codeError for the test.
func useStubCodes(t *testing.T) {
	t.Helper()
	commandCode = stubCommandCode
	t.Cleanup(func() { commandCode = mongoconn.CommandCode })
}

// Names of the commands in the journal.
const (
	lockName    = "fsync lock forBackup"
	unlockName  = "fsyncUnlock"
	currentName = "currentOp $ownOps"
)

// freezeAnswers are the answers of a server to a successful Freeze and a Thaw.
func freezeAnswers() map[string][]answer {
	return map[string][]answer{lockName: {lockedOnce}, currentName: {shownLocked},
		unlockName: {unlocked}}
}

func Test_freezer_Freeze(t *testing.T) {
	useStubCodes(t)
	tests := []struct {
		name        string
		stand       func() *stand
		wantErr     string
		wantCalls   []string
		wantFrozen  bool
		wantUnknown bool
	}{
		{name: "lock", stand: func() *stand { return newStand(freezeAnswers()) },
			wantCalls:  []string{"open", "version", lockName, currentName},
			wantFrozen: true},
		{name: "open fails", wantErr: "refused",
			stand: func() *stand {
				s := newStand()
				s.openErr = errors.New("refused")
				return s
			},
			wantCalls: []string{"open"}},
		{name: "unsupported version", wantErr: "not supported",
			stand: func() *stand {
				s := newStand(freezeAnswers())
				s.servers[0].versionErr = errors.New("version 6.0.1 is not supported")
				return s
			},
			wantCalls: []string{"open", "version", "close"}},
		{name: "lock timed out", wantErr: "mongo server lock timed out",
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {lockTimedOut}})
			},
			wantCalls: []string{"open", "version", lockName, "close"}},
		{name: "lock refused", wantErr: "take fsyncLock",
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {unauthorized}})
			},
			wantCalls: []string{"open", "version", lockName, "close"}},
		{name: "lock interrupted", wantErr: "take fsyncLock", wantUnknown: true,
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {interrupted}})
			},
			wantCalls: []string{"open", "version", lockName, "close"}},
		{name: "lock max time expired", wantErr: "take fsyncLock", wantUnknown: true,
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {maxTimeOut}})
			},
			wantCalls: []string{"open", "version", lockName, "close"}},
		{name: "lost reply of the lock", wantErr: "take fsyncLock", wantUnknown: true,
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {lost}})
			},
			wantCalls: []string{"open", "version", lockName, "close"}},
		{name: "server already locked", wantErr: "already locked: lockCount 2",
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {lockedTwice},
					unlockName: {unlocked}})
			},
			wantCalls: []string{"open", "version", lockName, unlockName, "close"}},
		{name: "lock gone before the check", wantErr: "not locked after fsyncLock",
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {lockedOnce},
					currentName: {shownFree}, unlockName: {notLocked}})
			},
			wantCalls: []string{"open", "version", lockName, currentName, unlockName,
				"close"}},
		{name: "check fails", wantErr: "check fsyncLock",
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {lockedOnce},
					currentName: {lost}, unlockName: {unlocked}})
			},
			wantCalls: []string{"open", "version", lockName, currentName, unlockName,
				"close"}},
		{name: "release after a failed check is lost",
			wantErr: "release fsyncLock", wantUnknown: true,
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {lockedOnce},
					currentName: {lost}, unlockName: {lost}})
			},
			wantCalls: []string{"open", "version", lockName, currentName, unlockName,
				"close"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := tt.stand()
			f := newFreezer(s.open)
			err := f.Freeze(context.Background())
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Freeze() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(),
				tt.wantErr)) {
				t.Fatalf("Freeze() error = %v, want %q", err, tt.wantErr)
			}
			if got := s.calls(); !slices.Equal(got, tt.wantCalls) {
				t.Errorf("calls = %q, want %q", got, tt.wantCalls)
			}
			if f.frozen != tt.wantFrozen || f.unknown != tt.wantUnknown {
				t.Errorf("frozen, unknown = %t, %t, want %t, %t", f.frozen, f.unknown,
					tt.wantFrozen, tt.wantUnknown)
			}
		})
	}
}

// Test_freezer_Freeze_version checks the minimum version 7.0.2 of the provider: an older
// server or an unreadable version fails before fsyncLock with a known outcome.
func Test_freezer_Freeze_version(t *testing.T) {
	useStubCodes(t)
	tests := []struct {
		version string
		wantErr string
	}{
		{version: "7.0.0", wantErr: "version 7.0.0 is not supported"},
		{version: "7.0.1", wantErr: "version 7.0.1 is not supported"},
		{version: "7.0.1-rc0", wantErr: "version 7.0.1-rc0 is not supported"},
		{version: "6.0.20", wantErr: "version 6.0.20 is not supported"},
		{version: "7.0.2"},
		{version: "7.0.10"},
		{version: "7.0.2-rc0"},
		{version: "7.1.0"},
		{version: "8.0.4"},
		{version: "8.0.0-rc1"},
		{version: "7.0", wantErr: "cannot read the version"},
		{version: "seven", wantErr: "cannot read the version"},
	}
	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			s := newStand(freezeAnswers())
			s.servers[0].version = tt.version
			f := newFreezer(s.open)
			err := f.Freeze(context.Background())
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Freeze() error = %v", err)
				}
				want := []string{"open", "version", lockName, currentName}
				if got := s.calls(); !slices.Equal(got, want) {
					t.Errorf("calls = %q, want %q", got, want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Freeze() error = %v, want %q", err, tt.wantErr)
			}
			if tt.version == "7.0.0" && !strings.Contains(err.Error(), "7.0.2 or newer") {
				t.Errorf("Freeze() error = %q, want the minimum 7.0.2", err)
			}
			want := []string{"open", "version", "close"}
			if got := s.calls(); !slices.Equal(got, want) {
				t.Errorf("calls = %q, want %q", got, want)
			}
			if f.frozen || f.unknown {
				t.Errorf("frozen, unknown = %t, %t, want false, false", f.frozen,
					f.unknown)
			}
			if err := f.Recover(context.Background()); err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			if got := s.calls(); len(got) != 0 {
				t.Errorf("calls of Recover = %q, want none", got)
			}
		})
	}
}

// Test_freezer_Freeze_canceled checks that a context that ended before fsyncLock stops
// Freeze with the error of the context, without the command and with a known outcome.
func Test_freezer_Freeze_canceled(t *testing.T) {
	useStubCodes(t)
	before, cancelBefore := context.WithCancel(context.Background())
	cancelBefore()
	tests := []struct {
		name      string
		ctx       context.Context
		cancelIn  bool
		wantCalls []string
	}{
		{name: "ended during Version", ctx: context.Background(), cancelIn: true,
			wantCalls: []string{"open", "version", "close"}},
		{name: "ended before Freeze", ctx: before,
			wantCalls: []string{"open canceled", "version canceled", "close"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(tt.ctx)
			defer cancel()
			s := newStand(freezeAnswers())
			if tt.cancelIn {
				s.servers[0].onVersion = cancel
			}
			f := newFreezer(s.open)
			if err := f.Freeze(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Freeze() error = %v, want context.Canceled", err)
			}
			if got := s.calls(); !slices.Equal(got, tt.wantCalls) {
				t.Errorf("calls = %q, want %q", got, tt.wantCalls)
			}
			if f.frozen || f.unknown {
				t.Errorf("frozen, unknown = %t, %t, want false, false", f.frozen,
					f.unknown)
			}
			if err := f.Recover(context.Background()); err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			if got := s.calls(); len(got) != 0 {
				t.Errorf("calls of Recover = %q, want none", got)
			}
		})
	}
}

func Test_freezer_Freeze_again(t *testing.T) {
	useStubCodes(t)
	s := newStand(freezeAnswers(), freezeAnswers())
	f := newFreezer(s.open)
	for range 2 {
		if err := f.Freeze(context.Background()); err != nil {
			t.Fatalf("Freeze() error = %v", err)
		}
	}
	want := []string{"open", "version", lockName, currentName, unlockName, "close",
		"open", "version", lockName, currentName}
	if got := s.calls(); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

func Test_freezer_Thaw(t *testing.T) {
	useStubCodes(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name        string
		ctx         context.Context
		unlock      answer
		wantErr     string
		wantCalls   []string
		wantUnknown bool
	}{
		{name: "release", ctx: context.Background(), unlock: unlocked,
			wantCalls: []string{unlockName, "close"}},
		{name: "canceled context", ctx: canceled, unlock: unlocked,
			wantCalls: []string{unlockName, "close"}},
		{name: "lock released by another client", ctx: context.Background(),
			unlock: notLocked, wantErr: errReleased.Error(),
			wantCalls: []string{unlockName, "close"}},
		{name: "lost reply", ctx: context.Background(), unlock: lost,
			wantErr: "release fsyncLock", wantUnknown: true,
			wantCalls: []string{unlockName, "close"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(map[string][]answer{lockName: {lockedOnce},
				currentName: {shownLocked}, unlockName: {tt.unlock}})
			f := newFreezer(s.open)
			if err := f.Freeze(context.Background()); err != nil {
				t.Fatalf("Freeze() error = %v", err)
			}
			s.calls()
			err := f.Thaw(tt.ctx)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Thaw() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(),
				tt.wantErr)) {
				t.Fatalf("Thaw() error = %v, want %q", err, tt.wantErr)
			}
			if got := s.calls(); !slices.Equal(got, tt.wantCalls) {
				t.Errorf("calls = %q, want %q", got, tt.wantCalls)
			}
			if f.unknown != tt.wantUnknown {
				t.Errorf("unknown = %t, want %t", f.unknown, tt.wantUnknown)
			}
			if again := f.Thaw(context.Background()); !errors.Is(again, err) {
				t.Errorf("second Thaw() error = %v, want the first one %v", again, err)
			}
			if got := s.calls(); len(got) != 0 {
				t.Errorf("calls of the second Thaw = %q, want none", got)
			}
		})
	}
}

func Test_freezer_Thaw_withoutFreeze(t *testing.T) {
	useStubCodes(t)
	s := newStand(map[string][]answer{lockName: {lockTimedOut}})
	f := newFreezer(s.open)
	if err := f.Thaw(context.Background()); err != nil {
		t.Errorf("Thaw() without Freeze error = %v", err)
	}
	if err := f.Freeze(context.Background()); err == nil {
		t.Fatal("Freeze() error = nil, want the timeout")
	}
	s.calls()
	if err := f.Thaw(context.Background()); err != nil {
		t.Errorf("Thaw() after a failed Freeze error = %v", err)
	}
	if got := s.calls(); len(got) != 0 {
		t.Errorf("calls = %q, want none", got)
	}
}

func Test_freezer_Recover(t *testing.T) {
	useStubCodes(t)
	tests := []struct {
		name        string
		stand       func() *stand
		wantErr     string
		wantCalls   []string
		wantUnknown bool
	}{
		{name: "lock left",
			stand: func() *stand {
				return newStand(map[string][]answer{currentName: {shownLocked},
					unlockName: {unlocked}})
			},
			wantCalls: []string{"open", currentName, unlockName, "close"}},
		{name: "no lock",
			stand: func() *stand {
				return newStand(map[string][]answer{currentName: {shownFree}})
			},
			wantCalls: []string{"open", currentName, "close"}},
		{name: "lock gone before the release",
			stand: func() *stand {
				return newStand(map[string][]answer{currentName: {shownLocked},
					unlockName: {notLocked}})
			},
			wantCalls: []string{"open", currentName, unlockName, "close"}},
		{name: "open fails", wantErr: "refused", wantUnknown: true,
			stand: func() *stand {
				s := newStand()
				s.openErr = errors.New("refused")
				return s
			},
			wantCalls: []string{"open"}},
		{name: "check fails", wantErr: "check fsyncLock", wantUnknown: true,
			stand: func() *stand {
				return newStand(map[string][]answer{currentName: {lost}})
			},
			wantCalls: []string{"open", currentName, "close"}},
		{name: "release refused", wantErr: "release fsyncLock", wantUnknown: true,
			stand: func() *stand {
				return newStand(map[string][]answer{currentName: {shownLocked},
					unlockName: {unauthorized}})
			},
			wantCalls: []string{"open", currentName, unlockName, "close"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := tt.stand()
			f := newFreezer(s.open)
			err := f.Recover(context.Background())
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(),
				tt.wantErr)) {
				t.Fatalf("Recover() error = %v, want %q", err, tt.wantErr)
			}
			if got := s.calls(); !slices.Equal(got, tt.wantCalls) {
				t.Errorf("calls = %q, want %q", got, tt.wantCalls)
			}
			if f.unknown != tt.wantUnknown {
				t.Errorf("unknown = %t, want %t", f.unknown, tt.wantUnknown)
			}
		})
	}
}

// Test_freezer_Recover_canceled checks that Recover with a canceled context, as after
// an interrupt, still releases the lock.
func Test_freezer_Recover_canceled(t *testing.T) {
	useStubCodes(t)
	s := newStand(map[string][]answer{currentName: {shownLocked}, unlockName: {unlocked}})
	f := newFreezer(s.open)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.Recover(ctx); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	want := []string{"open", currentName, unlockName, "close"}
	if got := s.calls(); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// Test_freezer_Recover_known checks that Recover leaves the server alone when the
// freezer knows that no lock of it is left, and never releases the lock of a successful
// Freeze before Thaw.
func Test_freezer_Recover_known(t *testing.T) {
	useStubCodes(t)
	tests := []struct {
		name   string
		answer map[string][]answer
	}{
		{name: "window of a successful Freeze", answer: freezeAnswers()},
		{name: "lock timed out",
			answer: map[string][]answer{lockName: {lockTimedOut}}},
		{name: "server already locked",
			answer: map[string][]answer{lockName: {lockedTwice}, unlockName: {unlocked}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(tt.answer)
			f := newFreezer(s.open)
			_ = f.Freeze(context.Background())
			s.calls()
			for range 2 {
				if err := f.Recover(context.Background()); err != nil {
					t.Fatalf("Recover() error = %v", err)
				}
			}
			if got := s.calls(); len(got) != 0 {
				t.Errorf("calls of Recover = %q, want none", got)
			}
		})
	}
}

// Test_freezer_Recover_lostLock checks that Recover after a Freeze whose reply was lost
// releases the lock once and then knows the server.
func Test_freezer_Recover_lostLock(t *testing.T) {
	useStubCodes(t)
	s := newStand(map[string][]answer{lockName: {lost}},
		map[string][]answer{currentName: {shownLocked}, unlockName: {unlocked}})
	f := newFreezer(s.open)
	if err := f.Freeze(context.Background()); err == nil {
		t.Fatal("Freeze() error = nil, want the lost reply")
	}
	s.calls()
	for range 2 {
		if err := f.Recover(context.Background()); err != nil {
			t.Fatalf("Recover() error = %v", err)
		}
	}
	want := []string{"open", currentName, unlockName, "close"}
	if got := s.calls(); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// Test_freezer_Recover_lockError checks Recover of the same freezer after an error
// answer to fsyncLock: LockTimeout and Unauthorized leave nothing to do, any other error
// answer and a lost reply leave the outcome unknown, so Recover checks currentOp and
// releases a lock that it shows.
func Test_freezer_Recover_lockError(t *testing.T) {
	useStubCodes(t)
	tests := []struct {
		name      string
		lock      answer
		current   answer
		wantCalls []string
	}{
		{name: "lock timeout", lock: lockTimedOut},
		{name: "unauthorized", lock: unauthorized},
		{name: "interrupted with the lock", lock: interrupted, current: shownLocked,
			wantCalls: []string{"open", currentName, unlockName, "close"}},
		{name: "max time with the lock", lock: maxTimeOut, current: shownLocked,
			wantCalls: []string{"open", currentName, unlockName, "close"}},
		{name: "lost reply with the lock", lock: lost, current: shownLocked,
			wantCalls: []string{"open", currentName, unlockName, "close"}},
		{name: "interrupted without the lock", lock: interrupted, current: shownFree,
			wantCalls: []string{"open", currentName, "close"}},
		{name: "max time without the lock", lock: maxTimeOut, current: shownFree,
			wantCalls: []string{"open", currentName, "close"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStand(map[string][]answer{lockName: {tt.lock}},
				map[string][]answer{currentName: {tt.current},
					unlockName: {unlocked}})
			f := newFreezer(s.open)
			if err := f.Freeze(context.Background()); err == nil {
				t.Fatal("Freeze() error = nil, want the error of fsyncLock")
			}
			s.calls()
			for i, want := range [][]string{tt.wantCalls, nil} {
				if err := f.Recover(context.Background()); err != nil {
					t.Fatalf("Recover() #%d error = %v", i, err)
				}
				if got := s.calls(); !slices.Equal(got, want) {
					t.Errorf("calls of Recover #%d = %q, want %q", i, got, want)
				}
			}
		})
	}
}

// Test_freezer_Recover_lostReply checks Recover after a lost reply to fsyncLock: a
// server that shows no lock is an error that keeps the outcome unknown, because the
// request may still arrive; a shown lock is released once.
func Test_freezer_Recover_lostReply(t *testing.T) {
	useStubCodes(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{context.Background(), canceled} {
		s := newStand(map[string][]answer{lockName: {lost}},
			map[string][]answer{currentName: {shownFree}},
			map[string][]answer{currentName: {shownFree}},
			map[string][]answer{currentName: {shownLocked}, unlockName: {unlocked}})
		f := newFreezer(s.open)
		if err := f.Freeze(context.Background()); err == nil {
			t.Fatal("Freeze() error = nil, want the lost reply")
		}
		s.calls()
		free := []string{"open", currentName, "close"}
		for i := range 2 {
			err := f.Recover(ctx)
			if err == nil || !strings.Contains(err.Error(), "reply to fsyncLock was lost") {
				t.Fatalf("Recover() #%d error = %v, want the lost reply", i, err)
			}
			if got := s.calls(); !slices.Equal(got, free) {
				t.Errorf("calls of Recover #%d = %q, want %q", i, got, free)
			}
			if !f.unknown {
				t.Errorf("unknown after Recover #%d = false, want true", i)
			}
		}
		if err := f.Recover(ctx); err != nil {
			t.Fatalf("Recover() with the lock shown error = %v", err)
		}
		want := []string{"open", currentName, unlockName, "close"}
		if got := s.calls(); !slices.Equal(got, want) {
			t.Errorf("calls = %q, want %q", got, want)
		}
		if err := f.Recover(ctx); err != nil {
			t.Fatalf("Recover() after the release error = %v", err)
		}
		if got := s.calls(); len(got) != 0 {
			t.Errorf("calls of Recover after the release = %q, want none", got)
		}
	}
}

// Test_freezer_Recover_noLostLock checks that the lost reply of fsyncLock is forgotten
// by a successful Freeze, and that a new freezer and a lost reply of fsyncUnlock leave
// Recover as it was: a server without a lock needs nothing.
func Test_freezer_Recover_noLostLock(t *testing.T) {
	useStubCodes(t)
	tests := []struct {
		name  string
		stand func() *stand
		steps func(t *testing.T, f *freezer)
	}{
		{name: "new freezer",
			stand: func() *stand {
				return newStand(map[string][]answer{currentName: {shownFree}})
			},
			steps: func(*testing.T, *freezer) {}},
		{name: "lost reply of fsyncUnlock",
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {lockedOnce},
					currentName: {shownLocked}, unlockName: {lost}},
					map[string][]answer{currentName: {shownFree}})
			},
			steps: func(t *testing.T, f *freezer) {
				t.Helper()
				if err := f.Freeze(context.Background()); err != nil {
					t.Fatalf("Freeze() error = %v", err)
				}
				if err := f.Thaw(context.Background()); err == nil {
					t.Fatal("Thaw() error = nil, want the lost reply")
				}
			}},
		{name: "successful Freeze after a lost reply of fsyncLock",
			stand: func() *stand {
				return newStand(map[string][]answer{lockName: {lost}},
					freezeAnswers(), map[string][]answer{currentName: {shownFree}})
			},
			steps: func(t *testing.T, f *freezer) {
				t.Helper()
				if err := f.Freeze(context.Background()); err == nil {
					t.Fatal("Freeze() error = nil, want the lost reply")
				}
				if err := f.Freeze(context.Background()); err != nil {
					t.Fatalf("second Freeze() error = %v", err)
				}
				f.unknown = true
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := tt.stand()
			f := newFreezer(s.open)
			tt.steps(t, f)
			s.calls()
			if err := f.Recover(context.Background()); err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			want := []string{"open", currentName, "close"}
			if got := s.calls(); !slices.Equal(got, want) {
				t.Errorf("calls = %q, want %q", got, want)
			}
		})
	}
}

// refusingTransport is the transport local whose Dial fails.
type refusingTransport struct {
	transport.Transport
}

func (refusingTransport) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("dial refused by the test")
}

// passwordSecrets resolves every reference to the password of the test.
type passwordSecrets string

func (p passwordSecrets) Resolve(context.Context, secret.Ref) (secret.Value, error) {
	return secret.NewValue(string(p)), nil
}

// Test_serverOpener checks that a failed connection is an error without the password.
func Test_serverOpener(t *testing.T) {
	const password = "opener-test-password-1"
	tunnel := mongoconn.ThroughTunnel
	c := mongoconn.Config{Hosts: []string{"127.0.0.1:27017"}, // DevSkim: ignore DS162092
		User: valueOf("backup"), Password: "env:MONGO_PASSWORD", Through: &tunnel}
	open := serverOpener(c, refusingTransport{Transport: transport.NewLocal()},
		passwordSecrets(password), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv, err := open(ctx)
	if err == nil {
		closeServer(ctx, srv)
		t.Fatal("open() error = nil, want the error of the connection")
	}
	if strings.Contains(err.Error(), password) {
		t.Errorf("open() error = %q holds the password", err)
	}
}
