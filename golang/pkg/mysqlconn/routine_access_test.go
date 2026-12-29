// cspell:ignore mysqlconn

package mysqlconn_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

func TestPlace_RoutineAccess(t *testing.T) {
	// The row of USER() is app@host in HEX, and 0 is that of partial_revokes. The right
	// on the pattern hides no trigger only when the row of the name is lost.
	const head = "61707040686F7374\n"
	const pattern = "GRANT TRIGGER ON `app%`.* TO `app`@`%`\n"
	tests := []struct {
		name, database, grants string
		wantErr                string // part of the error of CheckTriggers
		wantQueryErr           string
	}{
		{name: "name", database: "app_x", grants: pattern},
		{name: "line feed", database: "app\n1", wantErr: "grant TRIGGER ON `app\n1`.*",
			grants: "GRANT SELECT ON `app\n1`.* TO `app`@`%`\n" + pattern},
		{name: "crlf", database: "app\r\n1", wantErr: "grant TRIGGER ON `app\r\n1`.*",
			grants: "GRANT SELECT ON `app\r\n1`.* TO `app`@`%`\n" + pattern},
		{name: "open name", grants: "GRANT SELECT ON `app\n1\n",
			wantQueryErr: "query grants: unexpected output"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAccountsClient(t, mysqlconn.FamilyMySQL, "8.4.10",
				accountsOutput{batch: head + "0\n" + tt.grants})
			port := 3306
			p := openPlace(t, mysqlconn.Config{BinDir: &f.dir, Host: ptr(testSocket),
				Port: &port}, mysqlconn.FamilyMySQL, &logRecorder{})
			access, err := p.RoutineAccess(context.Background())
			if tt.wantQueryErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantQueryErr) {
					t.Fatalf("Place.RoutineAccess() error = %v, want %q", err, tt.wantQueryErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Place.RoutineAccess() error = %v", err)
			}
			err = access.CheckTriggers(tt.database)
			if tt.wantErr == "" && err != nil || tt.wantErr != "" &&
				(err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("CheckTriggers() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestPlace_RoutineAccess_initCommand(t *testing.T) {
	const option = "--init-command=DO 0"
	f := newAccountsClient(t, mysqlconn.FamilyMySQL, "8.4.10",
		accountsOutput{batch: "61707040686F7374\n0\n"})
	port := 3306
	p := openPlace(t, mysqlconn.Config{BinDir: &f.dir, Host: ptr(testSocket), Port: &port},
		mysqlconn.FamilyMySQL, &logRecorder{})
	if _, err := p.RoutineAccess(context.Background()); err != nil {
		t.Fatalf("Place.RoutineAccess() error = %v", err)
	}
	if err := p.FixRoutineGrants(context.Background(), nil); err != nil {
		t.Fatalf("Place.FixRoutineGrants() error = %v", err)
	}
	var with []bool
	for _, call := range f.calls(t) {
		if !slices.ContainsFunc(call, func(arg string) bool {
			return strings.HasPrefix(arg, "--execute=")
		}) {
			with = append(with, slices.Contains(call, option))
		}
	}
	// The sessions of the rights and of the grants on routines.
	if !slices.Equal(with, []bool{true, false}) {
		t.Errorf("sessions with %s = %v, want [true false]", option, with)
	}
}
