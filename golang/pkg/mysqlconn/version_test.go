// cspell:ignore mariadb mysqlconn ubu

package mysqlconn_test

import (
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/mysqlconn"
)

// mysqlV and mariadbV return the versions of the families.
func mysqlV(major, minor, patch int) mysqlconn.Version {
	return mysqlconn.Version{Family: mysqlconn.FamilyMySQL, Major: major, Minor: minor,
		Patch: patch}
}

func mariadbV(major, minor, patch int) mysqlconn.Version {
	return mysqlconn.Version{Family: mysqlconn.FamilyMariaDB, Major: major, Minor: minor,
		Patch: patch}
}

func TestParseVersion(t *testing.T) {
	tests := []struct {
		name    string
		s       string
		want    mysqlconn.Version
		wantStr string
		wantErr string
	}{
		{
			name:    "mysql",
			s:       "8.4.13",
			want:    mysqlV(8, 4, 13),
			wantStr: "8.4.13",
		},
		{
			name:    "mysql with a suffix",
			s:       "9.7.4-log",
			want:    mysqlV(9, 7, 4),
			wantStr: "9.7.4",
		},
		{
			name:    "mariadb of a debian image",
			s:       "10.11.20-MariaDB-ubu2204",
			want:    mariadbV(10, 11, 20),
			wantStr: "10.11.20",
		},
		{
			name:    "mariadb",
			s:       "11.8.10-MariaDB",
			want:    mariadbV(11, 8, 10),
			wantStr: "11.8.10",
		},
		{
			name:    "two numbers",
			s:       "8.4",
			wantErr: `unexpected server version "8.4"`,
		},
		{
			name:    "text",
			s:       "oops 8.4.13",
			wantErr: `unexpected server version "oops 8.4.13"`,
		},
		{
			name:    "empty",
			wantErr: `unexpected server version ""`,
		},
		{
			name:    "number too large",
			s:       "99999999999999999999.4.1",
			wantErr: "version number",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mysqlconn.ParseVersion(tt.s)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseVersion() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseVersion() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("ParseVersion() = %+v, want %+v", got, tt.want)
			}
			if got.String() != tt.wantStr {
				t.Errorf("Version.String() = %q, want %q", got.String(), tt.wantStr)
			}
		})
	}
}
