// cspell:ignore mariadb mysqldump

package mysqldump

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func Test_routinesOff(t *testing.T) {
	tests := []struct {
		name string
		typ  string
		args []string
		want bool
	}{
		{name: "no args", typ: TypeMySQL},
		{name: "skip", typ: TypeMySQL, args: []string{"--skip-routines"}, want: true},
		{name: "disable", typ: TypeMySQL, args: []string{"--disable-routines"}, want: true},
		{name: "zero", typ: TypeMySQL, args: []string{"--routines=0"}, want: true},
		{name: "off", typ: TypeMySQL, args: []string{"--routines=off"}, want: true},
		{name: "false", typ: TypeMariaDB, args: []string{"--routines=false"}, want: true},
		{name: "among others", typ: TypeMySQL,
			args: []string{"--no-data", "--skip-routines", "--where", "x>1", "-t"}, want: true},
		{name: "last of two", typ: TypeMySQL, args: []string{"-R", "--skip-routines"},
			want: true},
		{name: "on again", typ: TypeMySQL, args: []string{"--skip-routines", "--routines"}},
		{name: "on again in a group", typ: TypeMySQL, args: []string{"--skip-routines", "-qR"}},
		{name: "on again with underscore", typ: TypeMySQL,
			args: []string{"--skip-routines", "--enable_routines"}},
		{name: "on again abbreviated", typ: TypeMariaDB,
			args: []string{"--skip-routines", "--rout"}},
		{name: "on again with a group before a dot", typ: TypeMariaDB,
			args: []string{"--skip-routines", "--client.routines"}},
		{name: "on again in the place of a value", typ: TypeMariaDB,
			args: []string{"--skip-routines", "--loose-parallel", "--routines"}},
		{name: "value of an option", typ: TypeMySQL, args: []string{"--where",
			"--skip-routines"}},
		{name: "prefix that leaves them on", typ: TypeMySQL,
			args: []string{"--skip-loose-routines"}},
		{name: "zero after skip", typ: TypeMySQL, args: []string{"--skip-routines=0"}},
		{name: "other option", typ: TypeMySQL, args: []string{"--skip-triggers"}},
		{name: "R in the value of a short option", typ: TypeMySQL,
			args: []string{"--skip-routines", "-wRegion=1"}, want: true},
		{name: "R in the value after other letters", typ: TypeMariaDB,
			args: []string{"--skip-routines", "-qwRegion=1"}, want: true},
		{name: "value of a short option apart", typ: TypeMySQL,
			args: []string{"--skip-routines", "-w", "Region=1"}, want: true},
		{name: "R after a value apart", typ: TypeMySQL,
			args: []string{"--skip-routines", "-w", "x>1", "-R"}},
		{name: "R before the letter of a value", typ: TypeMySQL,
			args: []string{"--skip-routines", "-Rwx>1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := routinesOff(tt.args, optionsOf(tt.typ)); got != tt.want {
				t.Errorf("routinesOff() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_triggersOff(t *testing.T) {
	tests := []struct {
		name string
		typ  string
		args []string
		want bool
	}{
		{name: "no args", typ: TypeMySQL},
		{name: "skip", typ: TypeMySQL, args: []string{"--skip-triggers"}, want: true},
		{name: "disable", typ: TypeMariaDB, args: []string{"--disable-triggers"}, want: true},
		{name: "zero", typ: TypeMySQL, args: []string{"--triggers=0"}, want: true},
		{name: "off", typ: TypeMySQL, args: []string{"--triggers=off"}, want: true},
		{name: "false", typ: TypeMySQL, args: []string{"--triggers=false"}, want: true},
		{name: "last of two", typ: TypeMySQL, args: []string{"--triggers", "--skip-triggers"},
			want: true},
		{name: "on again", typ: TypeMySQL, args: []string{"--skip-triggers", "--triggers"}},
		{name: "on again abbreviated", typ: TypeMariaDB,
			args: []string{"--skip-triggers", "--tri"}},
		{name: "prefix that leaves them on", typ: TypeMySQL,
			args: []string{"--skip-loose-triggers"}},
		{name: "other option", typ: TypeMySQL, args: []string{"--skip-routines"}},
		{name: "short option of the routines", typ: TypeMySQL,
			args: []string{"--skip-triggers", "-R"}, want: true},
		{name: "value of an option", typ: TypeMySQL, args: []string{"--where",
			"--skip-triggers"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := triggersOff(tt.args, optionsOf(tt.typ)); got != tt.want {
				t.Errorf("triggersOff() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSource_Run_routines(t *testing.T) {
	const dbGrant = "GRANT SELECT, SHOW VIEW, EVENT, TRIGGER ON `%`.* TO `backup`@`%`"
	const selects = "GRANT SELECT ON *.* TO `backup`@`%`"
	tests := []struct {
		name   string
		typ    string
		args   []string
		grants []string
		// partial is the row of partial_revokes, that of newFake when empty.
		partial string
		// failed maps the databases without a dump to a part of their error.
		failed map[string]string
	}{
		{name: "mysqldump without the right", typ: TypeMySQL, grants: []string{dbGrant},
			failed: map[string]string{"alpha": "SHOW_ROUTINE", "beta": "--skip-routines"}},
		{name: "mysqldump with routines off", typ: TypeMySQL,
			args: []string{"--skip-routines"}, grants: []string{dbGrant}},
		{name: "mysqldump with the right revoked on one database", typ: TypeMySQL,
			grants: []string{"GRANT SELECT, TRIGGER ON *.* TO `backup`@`%`",
				"REVOKE SELECT ON `alpha`.* FROM `backup`@`%`"},
			failed: map[string]string{"alpha": "SHOW_ROUTINE"}},
		{name: "mariadb-dump with the right on one database", typ: TypeMariaDB,
			grants: []string{"GRANT TRIGGER ON *.* TO `backup`@`%`",
				"GRANT SHOW CREATE ROUTINE ON `beta`.* TO `backup`@`%`"},
			failed: map[string]string{"alpha": "SHOW CREATE ROUTINE ON `alpha`.*"}},
		{name: "mysqldump without the right on triggers", typ: TypeMySQL,
			grants: []string{selects}, failed: map[string]string{
				"alpha": "grant TRIGGER ON `alpha`.*", "beta": "--skip-triggers"}},
		{name: "mariadb-dump with the right on triggers of one database", typ: TypeMariaDB,
			grants: []string{selects, "GRANT TRIGGER ON `beta`.* TO `backup`@`%`"},
			failed: map[string]string{"alpha": "grant TRIGGER ON `alpha`.*"}},
		{name: "mysqldump with triggers off", typ: TypeMySQL,
			args: []string{"--skip-triggers"}, grants: []string{selects}},
		{name: "mysqldump without both rights", typ: TypeMySQL,
			grants: []string{"GRANT USAGE ON *.* TO `backup`@`%`"},
			failed: map[string]string{
				"alpha": "--skip-routines in args; the account may not see every trigger",
				"beta":  "SHOW_ROUTINE"}},
		{name: "mysqldump with a literal pattern", typ: TypeMySQL, partial: "1",
			grants: []string{selects, "GRANT TRIGGER ON `%`.* TO `backup`@`%`"},
			failed: map[string]string{"alpha": "TRIGGER ON `alpha`.*",
				"beta": "TRIGGER ON `beta`.*"}},
		{name: "mysqldump with an unexpected mode", typ: TypeMySQL, partial: "ON",
			grants: []string{dbGrant}, failed: map[string]string{
				"alpha": "query grants: unexpected output",
				"beta":  "query grants: unexpected output"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, tt.typ)
			f.databases = []string{"alpha", "beta"}
			f.outcomes = map[string]outcome{"alpha": {stdout: sqlDump("alpha")},
				"beta": {stdout: sqlDump("beta")}}
			f.grants = tt.grants
			if tt.partial != "" {
				f.partial = tt.partial
			}
			dst := t.TempDir()
			_, rec, err := runWith(context.Background(), t, Config{Args: tt.args}, f, dst)
			if (err != nil) != (len(tt.failed) > 0) {
				t.Fatalf("Source.Run() error = %v, want failed %v", err, tt.failed)
			}
			records := map[string]string{}
			for _, r := range rec.records(t, "source item failed") {
				item, _ := r["item"].(string)
				records[item], _ = r["error"].(string)
			}
			for _, database := range f.databases {
				want := string(sqlDump(database))
				part, failed := tt.failed[database]
				if failed {
					want = "<absent>"
				}
				if got := readFile(t, filepath.Join(dst, database+".sql")); got != want {
					t.Errorf("%s.sql = %q, want %q", database, got, want)
				}
				if got, ok := records[database]; ok != failed || !strings.Contains(got, part) {
					t.Errorf("record of %s = %q, want failed %v with %q", database, got, failed,
						part)
				}
			}
		})
	}
}

func TestSource_Run_sessionUser(t *testing.T) {
	// The rows of USER() in HEX: app@host and the anonymous @localhost.
	const app, anonymous = "61707040686F7374", "406C6F63616C686F7374"
	skip := []string{"--skip-routines", "--skip-triggers"}
	tests := []struct {
		name, session string
		user          *string
		args          []string
		// wantUser is the --user of the dump program, wantErr a part of the error.
		wantUser, wantErr string
	}{
		{name: "user of the session", session: app, args: []string{"--no-data"},
			wantUser: "app"},
		{name: "user is set", user: ptr("own"), session: "unused", wantUser: "own"},
		// The last --user wins over that of the empty user.
		{name: "empty user", user: ptr(""), session: app, wantUser: " app"},
		{name: "empty user, anonymous", user: ptr(""), session: anonymous,
			wantErr: "set user"},
		{name: "anonymous", session: anonymous, wantErr: "set user"},
		{name: "unexpected", session: "unexpected", wantErr: "unexpected output"},
		{name: "routines off", session: anonymous, args: skip},
		{name: "routines off only", session: app, args: skip[:1], wantUser: "app"},
		{name: "triggers off only", session: app, args: skip[1:], wantUser: "app"},
	}
	for _, typ := range []string{TypeMySQL, TypeMariaDB} {
		for _, tt := range tests {
			t.Run(typ+" "+tt.name, func(t *testing.T) {
				f := newFake(t, typ)
				f.session = tt.session
				f.databases = []string{"alpha"}
				f.outcomes = map[string]outcome{"alpha": {stdout: sqlDump("alpha")}}
				c := Config{Args: tt.args}
				c.User = tt.user
				_, rec, err := runWith(context.Background(), t, c, f, t.TempDir())
				calls := readCalls(t, f)
				if tt.wantErr != "" {
					if err == nil || !strings.Contains(rec.buf.String(), tt.wantErr) || calls != nil {
						t.Errorf("Source.Run() = %v, calls %q, records %s, want %q and no call", err,
							calls, rec.buf.String(), tt.wantErr)
					}
					return
				}
				if err != nil || len(calls) != 1 {
					t.Fatalf("Source.Run() error = %v, calls %q", err, calls)
				}
				var users []string
				for _, arg := range calls[0] {
					if user, ok := strings.CutPrefix(arg, "--user="); ok {
						users = append(users, user)
					}
				}
				if got := strings.Join(users, " "); got != tt.wantUser {
					t.Errorf("--user = %q in %q, want %q", got, calls[0], tt.wantUser)
				}
				end := strings.Join(append(tt.args[:len(tt.args):len(tt.args)], "--"), " ")
				if call := strings.Join(calls[0], " "); !strings.HasSuffix(call, " "+end+" alpha") {
					t.Errorf("call = %q, want args before --", call)
				}
			})
		}
	}
}

func TestSource_Run_routineGrants(t *testing.T) {
	create := "CREATE USER `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS " + fakeHash
	f := newFake(t, TypeMySQL)
	f.accounts = []string{"617070:25:N:::"}
	f.batch = &outcome{stdout: globalsBatch(create)}
	// The database is д, which the table holds as the characters Ð´ of latin1.
	f.routines = []string{"617070:617070:3:25:25:1:C390C2B4:D0B4:2:70:70:1:" +
		"PROCEDURE:Execute:0"}
	f.databases = []string{"alpha"}
	f.outcomes = map[string]outcome{"alpha": {stdout: sqlDump("alpha")}}
	dst := t.TempDir()
	if _, _, err := runWith(context.Background(), t, Config{Globals: ptr(true)}, f,
		dst); err != nil {
		t.Fatalf("Source.Run() error = %v", err)
	}
	text := readFile(t, filepath.Join(dst, "_globals.sql"))
	want := "GRANT EXECUTE ON PROCEDURE `д`.`p` TO `app`@`%`;\n"
	if !strings.Contains(text, want) {
		t.Errorf("_globals.sql = %q, want %q in it", text, want)
	}
	f.routines = []string{"unexpected"}
	_, rec, err := runWith(context.Background(), t, Config{Globals: ptr(true)}, f, dst)
	if err == nil || !strings.Contains(err.Error(), "_globals: query routine grants: ") {
		t.Errorf("Source.Run() error = %v, want one of the routine grants", err)
	}
	if strings.Contains(rec.buf.String(), fakeHash) {
		t.Errorf("records hold the hash: %s", rec.buf.String())
	}
}

func TestSource_Run_routineAccessFailed(t *testing.T) {
	f := newFake(t, TypeMySQL)
	f.grantCode = 1
	f.accounts = []string{"617070:25:N:::"}
	f.batch = &outcome{stdout: globalsBatch("CREATE USER `app`@`%`")}
	f.databases = []string{"alpha"}
	f.outcomes = map[string]outcome{"alpha": {stdout: sqlDump("alpha")}}
	dst := t.TempDir()
	_, rec, err := runWith(context.Background(), t, Config{Globals: ptr(true)}, f, dst)
	if err == nil {
		t.Fatal("Source.Run() error = nil, want one of alpha")
	}
	if got := readFile(t, filepath.Join(dst, "alpha.sql")); got != "<absent>" {
		t.Errorf("alpha.sql = %q, want no file", got)
	}
	if got := readFile(t, filepath.Join(dst, "_globals.sql")); got == "<absent>" {
		t.Error("_globals.sql is absent, want it in spite of the error of alpha")
	}
	if !strings.Contains(rec.buf.String(), "query grants: ") {
		t.Errorf("records = %s, want the error of the query", rec.buf.String())
	}
}
