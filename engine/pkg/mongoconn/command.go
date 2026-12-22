// cspell:ignore mongoconn

// Package mongoconn is documented in mongoconn.go.
package mongoconn

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// commandError is an error of RunAdmin that the server answered: the error of the
// server as newServerError makes it and the code of the reply.
type commandError struct {
	err  error
	code int32
}

func (e *commandError) Error() string {
	return e.err.Error()
}

// Unwrap returns the error of the server, so errors.Is matches what it matches.
func (e *commandError) Unwrap() error {
	return e.err
}

// RunAdmin runs cmd on the database admin with the client of the Server and the read
// preference of the fields, as the other commands of the Server, and decodes the reply
// into out. Its error is as those of the other commands, with the first key of cmd as
// the operation; when the server answered with an error, CommandCode gives its code.
func (s *Server) RunAdmin(ctx context.Context, cmd bson.D, out any) error {
	err := s.client.Database("admin").RunCommand(ctx, cmd, s.runOptions()).Decode(out)
	if err != nil {
		return newAdminError(s.built, cmd, err)
	}
	return nil
}

// newAdminError returns err of the command cmd on the server of b: the error of
// newServerError, inside a commandError with the code when err is a reply of the
// server. The code is taken before newServerError, which keeps no cause. The driver
// wraps an error of the connection in a CommandError without a code too; it is no reply.
func newAdminError(b *Built, cmd bson.D, err error) error {
	op := "command"
	if len(cmd) > 0 {
		op = cmd[0].Key
	}
	var reply mongo.CommandError
	hasCode := errors.As(err, &reply) && reply.Code != 0
	wrapped := newServerError(b, op, err)
	if hasCode {
		return &commandError{err: wrapped, code: reply.Code}
	}
	return wrapped
}

// CommandCode returns the code of the reply of the server in an error of RunAdmin and
// whether the server answered. A lost reply, an error of the connection and the end of
// the context have no code.
func CommandCode(err error) (int32, bool) {
	var e *commandError
	if errors.As(err, &e) {
		return e.code, true
	}
	return 0, false
}
