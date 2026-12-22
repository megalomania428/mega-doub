// cspell:ignore mongoconn

package mongoconn

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func Test_newAdminError(t *testing.T) {
	t.Parallel()
	const secretValue = "admin-test-secret-1"
	b := &Built{Address: "mongodb://backup@127.0.0.1:27017/", Through: ThroughDirect,
		masks: []string{secretValue}}
	notLocked := mongo.CommandError{Code: 20, Name: "IllegalOperation",
		Message: "fsyncUnlock called when not locked " + secretValue}
	tests := []struct {
		name       string
		cmd        bson.D
		err        error
		wantText   string
		wantCode   int32
		wantCoded  bool
		wantCancel bool
	}{
		{
			name: "reply of the server",
			cmd:  bson.D{{Key: "fsyncUnlock", Value: 1}},
			err:  notLocked,
			wantText: "mongo fsyncUnlock mongodb://backup@127.0.0.1:27017/ through " +
				"direct: ",
			wantCode:  20,
			wantCoded: true,
		},
		{
			name:      "wrapped reply of the server",
			cmd:       bson.D{{Key: "fsync", Value: 1}, {Key: "lock", Value: true}},
			err:       fmt.Errorf("decode: %w", notLocked),
			wantText:  "mongo fsync mongodb://backup@127.0.0.1:27017/ through direct: ",
			wantCode:  20,
			wantCoded: true,
		},
		{
			name:     "error of the connection in a driver error without a code",
			cmd:      bson.D{{Key: "fsync", Value: 1}},
			err:      mongo.CommandError{Code: 0, Message: "connection closed"},
			wantText: "mongo fsync mongodb://backup@127.0.0.1:27017/ through direct: ",
		},
		{
			name: "canceled context",
			cmd:  bson.D{{Key: "currentOp", Value: 1}},
			err:  fmt.Errorf("read: %w %s", context.Canceled, secretValue),
			wantText: "mongo currentOp mongodb://backup@127.0.0.1:27017/ through " +
				"direct: ",
			wantCancel: true,
		},
		{
			name:     "no command",
			err:      errors.New("connection closed"),
			wantText: "mongo command mongodb://backup@127.0.0.1:27017/ through direct: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := newAdminError(b, tt.cmd, tt.err)
			if !strings.HasPrefix(err.Error(), tt.wantText) {
				t.Errorf("newAdminError() = %q, want the prefix %q", err, tt.wantText)
			}
			if strings.Contains(err.Error(), secretValue) {
				t.Errorf("newAdminError() = %q holds the secret", err)
			}
			code, coded := CommandCode(err)
			if code != tt.wantCode || coded != tt.wantCoded {
				t.Errorf("CommandCode() = %d, %t, want %d, %t", code, coded, tt.wantCode,
					tt.wantCoded)
			}
			if got := errors.Is(err, context.Canceled); got != tt.wantCancel {
				t.Errorf("errors.Is(err, context.Canceled) = %t, want %t", got,
					tt.wantCancel)
			}
		})
	}
}

func TestCommandCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		err       error
		wantCode  int32
		wantCoded bool
	}{
		{name: "nil"},
		{name: "reply of the driver outside RunAdmin",
			err: mongo.CommandError{Code: 20, Name: "IllegalOperation"}},
		{name: "plain error", err: errors.New("lost")},
		{name: "error of RunAdmin",
			err:      &commandError{err: errors.New("mongo fsync"), code: 24},
			wantCode: 24, wantCoded: true},
		{name: "wrapped error of RunAdmin",
			err: fmt.Errorf("take: %w",
				&commandError{err: errors.New("mongo fsync"), code: 13}),
			wantCode: 13, wantCoded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			code, coded := CommandCode(tt.err)
			if code != tt.wantCode || coded != tt.wantCoded {
				t.Errorf("CommandCode() = %d, %t, want %d, %t", code, coded, tt.wantCode,
					tt.wantCoded)
			}
		})
	}
}
