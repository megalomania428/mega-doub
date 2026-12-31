// cspell:ignore mariadb mysqlconn

// Package mysqlconn is documented in mysqlconn.go.
package mysqlconn

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Family is the family of a server and of its programs; the type of a source sets it.
type Family string

// The families of the servers.
const (
	FamilyMySQL   Family = "mysql"
	FamilyMariaDB Family = "mariadb"
)

// mariadbMark is in the versions of MariaDB, such as 11.8.10-MariaDB-ubu2404.
const mariadbMark = "-MariaDB"

// Version is the version of a server or of a program with its family.
type Version struct {
	Family Family
	Major  int
	Minor  int
	Patch  int
}

// VERSION() starts with the version, such as 8.4.13; --version shows "Ver 8.4.13" at
// MySQL and "11.8.10-MariaDB" at MariaDB, whose "Ver 15.1" is the version of the client.
var (
	serverRe      = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)`)
	mysqlProgRe   = regexp.MustCompile(`\bVer ([0-9]+)\.([0-9]+)\.([0-9]+)`)
	mariadbProgRe = regexp.MustCompile(`\b([0-9]+)\.([0-9]+)\.([0-9]+)-MariaDB`)
)

// minimumSeries are the oldest supported series of the families.
var minimumSeries = map[Family]Version{
	FamilyMySQL:   {Family: FamilyMySQL, Major: 8, Minor: 4},
	FamilyMariaDB: {Family: FamilyMariaDB, Major: 10, Minor: 11},
}

// ParseVersion returns the version of the output of VERSION(): MariaDB when it holds
// -MariaDB, otherwise MySQL.
func ParseVersion(s string) (Version, error) {
	m := serverRe.FindStringSubmatch(s)
	if m == nil {
		return Version{}, fmt.Errorf("unexpected server version %q", s)
	}
	family := FamilyMySQL
	if strings.Contains(s, mariadbMark) {
		family = FamilyMariaDB
	}
	return newVersion(family, m[1:])
}

// String returns major.minor.patch, such as 8.4.13.
func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// before reports whether the series major.minor of v is older than that of w.
func (v Version) before(w Version) bool {
	return v.Major < w.Major || v.Major == w.Major && v.Minor < w.Minor
}

// newVersion returns the version of the family from the numbers major, minor and patch.
func newVersion(family Family, nums []string) (Version, error) {
	v := Version{Family: family}
	for i, field := range []*int{&v.Major, &v.Minor, &v.Patch} {
		n, err := strconv.Atoi(nums[i])
		if err != nil {
			return Version{}, fmt.Errorf("version number %q: %w", nums[i], err)
		}
		*field = n
	}
	return v, nil
}

// checkServer returns the error of a server of another family than want or older than
// the oldest supported series of its family: MySQL 8.4 or MariaDB 10.11.
func checkServer(v Version, want Family) error {
	if v.Family != want {
		return fmt.Errorf("%s server version %s is not supported: %s is required",
			v.Family, v, want)
	}
	if low := minimumSeries[v.Family]; v.before(low) {
		return fmt.Errorf("%s server version %s is not supported: "+
			"%d.%d or newer is required", v.Family, v, low.Major, low.Minor)
	}
	return nil
}

// programVersion returns the version of a program from the output of its --version.
func programVersion(out string) (Version, bool) {
	family, m := FamilyMariaDB, mariadbProgRe.FindStringSubmatch(out)
	if m == nil {
		family, m = FamilyMySQL, mysqlProgRe.FindStringSubmatch(out)
	}
	if m == nil {
		return Version{}, false
	}
	v, err := newVersion(family, m[1:])
	return v, err == nil
}
