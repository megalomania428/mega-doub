// cspell:ignore gtid mysqlconn

package mysqlconn

import (
	"errors"
	"reflect"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/megalomania428/mega-doub/pkg/transport"
)

func Test_parseRows(t *testing.T) {
	type args struct {
		out []string
	}
	tests := []struct {
		name    string
		args    args
		want    []map[string]string
		wantErr bool
	}{
		{name: "no rows", args: args{out: nil}},
		{
			name: "rows",
			args: args{out: []string{"File\tPosition\tExecuted_Gtid_Set",
				"binlog.000003\t157\t", "binlog.000004\t4\tNULL"}},
			want: []map[string]string{
				{"File": "binlog.000003", "Position": "157", "Executed_Gtid_Set": ""},
				{"File": "binlog.000004", "Position": "4", "Executed_Gtid_Set": ""},
			},
		},
		{
			name: "escapes",
			args: args{out: []string{"v", `a\nb\tc\\n\0`}},
			want: []map[string]string{{"v": "a\nb\tc\\n\x00"}},
		},
		{
			name: "names as they are",
			args: args{out: []string{`a\nb`, "1"}},
			want: []map[string]string{{`a\nb`: "1"}},
		},
		{
			name:    "fewer values than columns",
			args:    args{out: []string{"File\tPosition", "binlog.000003"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRows(tt.args.out)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseRows() error = %v, wantErr %v", err, tt.wantErr)
			}
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseRows() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_withServerError(t *testing.T) {
	type args struct {
		err error
	}
	plain := errors.New("plain failure")
	tests := []struct {
		name       string
		args       args
		wantNumber uint16 // 0 for no server error
		wantState  string
		wantText   string
	}{
		{name: "nil", args: args{err: nil}},
		{name: "not an exit error", args: args{err: plain}},
		{
			name: "mysql",
			args: args{err: &transport.ExitError{Path: "mysql", Code: 1,
				Stderr: "ERROR 1205 (HY000) at line 5: Lock wait timeout exceeded\n"}},
			wantNumber: 1205, wantState: "HY000", wantText: "Lock wait timeout exceeded",
		},
		{
			name: "mariadb with the statement",
			args: args{err: &transport.ExitError{Path: "mariadb", Code: 1,
				Stderr: "--------------\nFLUSH TABLES WITH READ LOCK\n--------------\n\n" +
					"ERROR 1227 (42000) at line 5: Access denied\n"}},
			wantNumber: 1227, wantState: "42000", wantText: "Access denied",
		},
		{
			name: "connection",
			args: args{err: &transport.ExitError{Path: "mysql", Code: 1,
				Stderr: "ERROR 1045 (28000): Access denied for user 'backup'\r\n"}},
			wantNumber: 1045, wantState: "28000",
			wantText: "Access denied for user 'backup'",
		},
		{
			name: "no error line",
			args: args{err: &transport.ExitError{Path: "mysql", Code: 2,
				Stderr: "mysql: unknown option '--no-login-paths'\n"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := withServerError(tt.args.err)
			if tt.args.err == nil {
				if got != nil {
					t.Fatalf("withServerError(nil) = %v, want nil", got)
				}
				return
			}
			if !errors.Is(got, tt.args.err) || got.Error() != tt.args.err.Error() {
				t.Errorf("withServerError() = %v, want the text of %v and it inside", got,
					tt.args.err)
			}
			var me *mysql.MySQLError
			found := errors.As(got, &me)
			switch {
			case tt.wantNumber == 0 && found:
				t.Errorf("withServerError() holds the server error %v, want none", me)
			case tt.wantNumber == 0:
			case !found:
				t.Errorf("withServerError() = %v, want the server error %d", got,
					tt.wantNumber)
			case me.Number != tt.wantNumber || string(me.SQLState[:]) != tt.wantState ||
				me.Message != tt.wantText:
				t.Errorf("server error = %d %q %q, want %d %q %q", me.Number,
					me.SQLState[:], me.Message, tt.wantNumber, tt.wantState, tt.wantText)
			}
		})
	}
}
