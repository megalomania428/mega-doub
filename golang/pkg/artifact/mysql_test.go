// cspell:ignore aria backuped binlog datadir gtid ibbackup ibdata innodb mariadb
// cspell:ignore mbstream mysqld percona tsqllint uuid XBSTCK xtrabackup

package artifact

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// copySample holds the service files of a physical copy as a server of the test stand
// wrote them. --prepare changes only the first line of the checkpoints.
type copySample struct {
	server      string
	prefix      string
	prepared    string // backup_type after --prepare
	checkpoints string
	info        string
}

// copySamples are the service files of each version of the test stand.
//
// jscpd:ignore-start
var copySamples = []copySample{
	{
		server:   "mysql-8.4",
		prefix:   "xtrabackup_",
		prepared: "full-prepared",
		checkpoints: "backup_type = full-backuped\n" +
			"from_lsn = 0\n" +
			"to_lsn = 29516480\n" +
			"last_lsn = 29516743\n" +
			"flushed_lsn = 29516480\n" +
			"redo_memory = 0\n" +
			"redo_frames = 0\n",
		info: "uuid = 4bc80189-0226-11f2-a3e2-3ed521423aec\n" +
			"name = \n" +
			"tool_name = xtrabackup\n" +
			"tool_command = --backup --datadir=/var/lib/mysql " +
			"--target-dir=/work/physical --user=root " +
			"--socket=/run/mysqld/mysqld.sock --parallel=1\n" +
			"tool_version = 8.4.0-8\n" +
			"ibbackup_version = 8.4.0-8\n" +
			"server_version = 8.4.13\n" +
			"server_flavor = MySQL Community Server - GPL\n" +
			"start_time = 2026-12-27 18:49:49\n" +
			"end_time = 2026-12-27 18:49:50\n" +
			"lock_time = 0\n" +
			"binlog_pos = filename 'mysql-bin.000006', position '158'\n" +
			"innodb_from_lsn = 0\n" +
			"innodb_to_lsn = 29516480\n" +
			"partial = N\n" +
			"incremental = N\n" +
			"format = file\n" +
			"compressed = N\n" +
			"encrypted = N\n" +
			"lock_ddl_type = ON\n" +
			"backup_size = 80409745\n",
	},
	{
		server:   "mysql-9.7",
		prefix:   "xtrabackup_",
		prepared: "full-prepared",
		checkpoints: "backup_type = full-backuped\n" +
			"from_lsn = 0\n" +
			"to_lsn = 29748918\n" +
			"last_lsn = 29749233\n" +
			"flushed_lsn = 29748918\n" +
			"redo_memory = 0\n" +
			"redo_frames = 0\n",
		info: "uuid = 6428d706-0226-11f2-882a-aeb6d0da0f11\n" +
			"name = \n" +
			"tool_name = xtrabackup\n" +
			"tool_command = --backup --datadir=/var/lib/mysql " +
			"--target-dir=/work/physical --user=root " +
			"--socket=/run/mysqld/mysqld.sock --parallel=1\n" +
			"tool_version = 9.7.1-rc1\n" +
			"ibbackup_version = 9.7.1-rc1\n" +
			"server_version = 9.7.4\n" +
			"server_flavor = MySQL Community Server - GPL\n" +
			"start_time = 2026-12-27 18:50:28\n" +
			"end_time = 2026-12-27 18:50:31\n" +
			"lock_time = 2\n" +
			"binlog_pos = filename 'mysql-bin.000006', position '198', GTID of the " +
			"last change '57700bba-0226-11f2-a0fd-aeb6d0da0f11:1-8'\n" +
			"innodb_from_lsn = 0\n" +
			"innodb_to_lsn = 29748918\n" +
			"partial = N\n" +
			"incremental = N\n" +
			"format = file\n" +
			"compressed = N\n" +
			"encrypted = N\n" +
			"lock_ddl_type = ON\n" +
			"backup_size = 80442665\n",
	},
	{
		server:   "mariadb-10.11",
		prefix:   "xtrabackup_",
		prepared: "log-applied",
		checkpoints: "backup_type = full-backuped\n" +
			"from_lsn = 0\n" +
			"to_lsn = 44760\n" +
			"last_lsn = 47181\n" +
			"recover_binlog_info = 0\n",
		info: "uuid = 74a8f317-0226-11f2-b2c2-aaae7904fda0\n" +
			"name = \n" +
			"tool_name = mariadb-backup\n" +
			"tool_command = --backup --datadir=/var/lib/mysql " +
			"--target-dir=/work/physical --user=root " +
			"--socket=/run/mysqld/mysqld.sock --parallel=1\n" +
			"tool_version = 10.11.20-MariaDB\n" +
			"ibbackup_version = 10.11.20-MariaDB\n" +
			"server_version = 10.11.20-MariaDB-ubu2204-log\n" +
			"start_time = 2026-12-27 18:50:57\n" +
			"end_time = 2026-12-27 18:50:59\n" +
			"lock_time = 0\n" +
			"binlog_pos = filename 'mysql-bin.000002', position '822', GTID of the " +
			"last change '0-1-3'\n" +
			"innodb_from_lsn = 0\n" +
			"innodb_to_lsn = 44760\n" +
			"partial = N\n" +
			"incremental = N\n" +
			"format = file\n" +
			"compressed = N\n",
	},
	{
		server:   "mariadb-11.4",
		prefix:   "mariadb_backup_",
		prepared: "log-applied",
		checkpoints: "backup_type = full-backuped\n" +
			"from_lsn = 0\n" +
			"to_lsn = 45685\n" +
			"last_lsn = 48183\n" +
			"recover_binlog_info = 0\n",
		info: "uuid = 80027255-0226-11f2-9876-1ab2df5f9ccf\n" +
			"name = \n" +
			"tool_name = mariadb-backup\n" +
			"tool_command = --backup --datadir=/var/lib/mysql " +
			"--target-dir=/work/physical --user=root " +
			"--socket=/run/mysqld/mysqld.sock --parallel=1\n" +
			"tool_version = 11.4.14-MariaDB\n" +
			"ibbackup_version = 11.4.14-MariaDB\n" +
			"server_version = 11.4.14-MariaDB-ubu2404-log\n" +
			"start_time = 2026-12-27 18:51:16\n" +
			"end_time = 2026-12-27 18:51:18\n" +
			"lock_time = 0\n" +
			"binlog_pos = filename 'mysql-bin.000002', position '822', GTID of the " +
			"last change '0-1-3'\n" +
			"innodb_from_lsn = 0\n" +
			"innodb_to_lsn = 45685\n" +
			"partial = N\n" +
			"incremental = N\n" +
			"format = file\n" +
			"compressed = N\n",
	},
	{
		server:   "mariadb-11.8",
		prefix:   "mariadb_backup_",
		prepared: "log-applied",
		checkpoints: "backup_type = full-backuped\n" +
			"from_lsn = 0\n" +
			"to_lsn = 45685\n" +
			"last_lsn = 48183\n" +
			"recover_binlog_info = 0\n",
		info: "uuid = 8e798db8-0226-11f2-8411-8e38c39fba74\n" +
			"name = \n" +
			"tool_name = mariadb-backup\n" +
			"tool_command = --backup --datadir=/var/lib/mysql " +
			"--target-dir=/work/physical --user=root " +
			"--socket=/run/mysqld/mysqld.sock --parallel=1\n" +
			"tool_version = 11.8.10-MariaDB\n" +
			"ibbackup_version = 11.8.10-MariaDB\n" +
			"server_version = 11.8.10-MariaDB-ubu2404-log\n" +
			"start_time = 2026-12-27 18:51:41\n" +
			"end_time = 2026-12-27 18:51:42\n" +
			"lock_time = 0\n" +
			"binlog_pos = filename 'mysql-bin.000002', position '822', GTID of the " +
			"last change '0-1-3'\n" +
			"innodb_from_lsn = 0\n" +
			"innodb_to_lsn = 45685\n" +
			"partial = N\n" +
			"incremental = N\n" +
			"format = file\n" +
			"compressed = N\n",
	},
}

// jscpd:ignore-end

// copyWith makes a directory with files of the given names and contents.
func copyWith(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// streamSample returns a trimmed real stream of the tests of pkg/xbstream.
func streamSample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "xbstream", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// chunk returns the header of a chunk of a stream: an end chunk is only the header.
func chunk(typ byte, name string) []byte {
	b := append([]byte("XBSTCK01"), 0, typ)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(name)))
	return append(b, name...)
}

// ends returns a stream of empty files.
func ends(names ...string) []byte {
	var b []byte
	for _, name := range names {
		b = append(b, chunk('E', name)...)
	}
	return b
}

// before returns the part of the stream data before the file name: a stream cut between
// two files.
func before(t *testing.T, data []byte, name string) []byte {
	t.Helper()
	i := bytes.Index(data, chunk('P', name))
	if i <= 0 {
		t.Fatalf("no file %q in the stream", name)
	}
	return data[:i]
}

func TestVerify_mysqlDump(t *testing.T) {
	samples := []struct {
		kind string
		name string
	}{
		{kind: KindMySQLPlain, name: "mysql-8.4.sql"},
		{kind: KindMySQLPlain, name: "mariadb-11.8.sql"},
		{kind: KindMySQLGlobals, name: "mysql-8.4-globals.sql"},
		{kind: KindMySQLGlobals, name: "mariadb-11.8-globals.sql"},
	}
	// crlf returns b with the lines ended by CRLF, also when b has them so already, as
	// after a checkout with core.autocrlf.
	crlf := func(b []byte) []byte {
		lf := bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		return bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))
	}
	for _, s := range samples {
		data := readSample(t, s.name)
		dos := crlf(data)
		tests := []struct {
			name    string
			data    []byte
			wantErr bool
		}{
			{name: "whole", data: data},
			{name: "cut in the marker", data: data[:len(data)-2], wantErr: true},
			{name: "cut before the marker", data: data[:len(data)-20], wantErr: true},
			{name: "cut in the middle", data: data[:len(data)/2], wantErr: true},
			{name: "damaged marker", data: patched(data, len(data)-3, 'x'), wantErr: true},
			{
				name:    "statement after the marker",
				data:    append(bytes.Clone(data), "SET @x = 1;\n"...),
				wantErr: true,
			},
			{
				name:    "line of pg_dump after the marker",
				data:    append(bytes.Clone(data), "\\unrestrict abc\n"...),
				wantErr: true,
			},
			{name: "empty lines after the marker", data: append(bytes.Clone(data), "\n\n"...)},
			{name: "CRLF whole", data: dos},
			{name: "CRLF cut in the marker", data: dos[:len(dos)-3], wantErr: true},
			{name: "empty", wantErr: true},
		}
		for _, tt := range tests {
			t.Run(s.name+" "+tt.name, func(t *testing.T) {
				err := Verify(context.Background(), s.kind, writeFile(t, tt.data))
				if (err != nil) != tt.wantErr {
					t.Errorf("Verify() error = %v, wantErr %v", err, tt.wantErr)
				}
				if errors.Is(err, ErrUnsupported) {
					t.Errorf("Verify() error = %v, want no %v", err, ErrUnsupported)
				}
			})
		}
	}
}

func TestVerify_mysqlStream(t *testing.T) {
	percona := streamSample(t, "percona-8.4.stream")
	maria10 := streamSample(t, "mariadb-10.11.stream")
	maria11 := streamSample(t, "mariadb-11.8.stream")
	service := ends("xtrabackup_checkpoints", "xtrabackup_info")
	tests := []struct {
		name    string
		kind    string
		data    []byte
		wantErr bool
		wantIs  error
	}{
		{name: "xtrabackup 8.4", kind: KindMySQLXbstream, data: percona},
		{name: "mariadb-backup 10.11", kind: KindMySQLMbstream, data: maria10},
		{name: "mariadb-backup 11.8", kind: KindMySQLMbstream, data: maria11},
		{
			name: "xtrabackup 8.4 cut between files", kind: KindMySQLXbstream,
			data: before(t, percona, "xtrabackup_info"), wantErr: true, wantIs: errNoService,
		},
		{
			name: "mariadb-backup 10.11 cut between files", kind: KindMySQLMbstream,
			data: before(t, maria10, "xtrabackup_info"), wantErr: true, wantIs: errNoService,
		},
		{
			name: "mariadb-backup 11.8 cut between files", kind: KindMySQLMbstream,
			data:    before(t, maria11, "mariadb_backup_info"),
			wantErr: true, wantIs: errNoService,
		},
		{
			name: "cut in a file", kind: KindMySQLXbstream,
			data: percona[:len(percona)/2], wantErr: true,
		},
		{
			name: "cut in the last chunk", kind: KindMySQLMbstream,
			data: maria11[:len(maria11)-1], wantErr: true,
		},
		{
			name: "cut in the signature", kind: KindMySQLXbstream,
			data: percona[:5], wantErr: true,
		},
		{
			name: "damaged data", kind: KindMySQLXbstream,
			data:    patched(percona, len(percona)/2, ^percona[len(percona)/2]),
			wantErr: true,
		},
		{
			name: "damaged data of mariadb-backup", kind: KindMySQLMbstream,
			data:    patched(maria11, len(maria11)/2, ^maria11[len(maria11)/2]),
			wantErr: true,
		},
		{
			name: "stream of the other format", kind: KindMySQLMbstream,
			data: percona, wantErr: true,
		},
		{
			name: "another version", kind: KindMySQLXbstream,
			data: patched(percona, 7, '2'), wantErr: true, wantIs: ErrUnsupported,
		},
		{
			name: "another version of mariadb-backup", kind: KindMySQLMbstream,
			data: patched(maria11, 6, '1'), wantErr: true, wantIs: ErrUnsupported,
		},
		{
			name: "another signature", kind: KindMySQLXbstream,
			data: patched(percona, 0, 'Y'), wantErr: true,
		},
		{
			name: "no digits in the version", kind: KindMySQLXbstream,
			data: patched(percona, 7, 'x'), wantErr: true,
		},
		{
			name: "another version in the second chunk", kind: KindMySQLXbstream,
			data:    append(ends("a"), "XBSTCK02"+string(service[8:])...),
			wantErr: true,
		},
		{
			name: "files after the info", kind: KindMySQLXbstream,
			data: append(bytes.Clone(percona), ends("xtrabackup_keys")...),
		},
		{
			name: "service files only", kind: KindMySQLXbstream, data: service,
		},
		{
			name: "service files of a database", kind: KindMySQLXbstream,
			data:    ends("db/xtrabackup_checkpoints", "db/xtrabackup_info"),
			wantErr: true, wantIs: errNoService,
		},
		{
			name: "service files of two programs", kind: KindMySQLMbstream,
			data:    ends("xtrabackup_checkpoints", "mariadb_backup_info"),
			wantErr: true, wantIs: errNoService,
		},
		{name: "empty", kind: KindMySQLXbstream, wantErr: true, wantIs: errEmpty},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Verify(context.Background(), tt.kind, writeFile(t, tt.data))
			if (err != nil) != tt.wantErr {
				t.Fatalf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Verify() error = %v, want %v", err, tt.wantIs)
			}
			if tt.wantIs == nil && errors.Is(err, ErrUnsupported) {
				t.Errorf("Verify() error = %v, want no %v", err, ErrUnsupported)
			}
		})
	}
}

func TestVerify_mysqlBackupSamples(t *testing.T) {
	for _, s := range copySamples {
		prepared := strings.Replace(s.checkpoints, "full-backuped", s.prepared, 1)
		for name, checkpoints := range map[string]string{
			"backup": s.checkpoints, "prepare": prepared,
		} {
			t.Run(s.server+" "+name, func(t *testing.T) {
				dir := copyWith(t, map[string]string{
					s.prefix + "checkpoints": checkpoints, s.prefix + "info": s.info,
				})
				if err := Verify(context.Background(), KindMySQLBackup, dir); err != nil {
					t.Errorf("Verify() error = %v", err)
				}
			})
		}
	}
}

func TestVerify_mysqlBackup(t *testing.T) {
	const points, info = "xtrabackup_checkpoints", "xtrabackup_info"
	good := copySamples[0]
	typed := func(typ string) string {
		return strings.Replace(good.checkpoints, "full-backuped", typ, 1)
	}
	edited := func(from, to string) string {
		return strings.Replace(good.checkpoints, from, to, 1)
	}
	tests := []struct {
		name   string
		files  map[string]string
		pass   bool
		wantIs error // nil: any error but ErrUnsupported
	}{
		{name: "empty directory", wantIs: errNoService},
		{
			name:   "no info",
			files:  map[string]string{points: good.checkpoints},
			wantIs: errNoService,
		},
		{
			name:   "no checkpoints",
			files:  map[string]string{info: good.info, "ibdata1": "x"},
			wantIs: errNoService,
		},
		{
			name: "files of two programs",
			files: map[string]string{
				points: good.checkpoints, "mariadb_backup_info": good.info,
			},
			wantIs: errNoService,
		},
		{
			name:   "empty info",
			files:  map[string]string{points: good.checkpoints, info: ""},
			wantIs: errEmpty,
		},
		{
			name: "cut info",
			files: map[string]string{
				points: good.checkpoints, info: good.info[:len(good.info)-5],
			},
			wantIs: errCutLine,
		},
		{
			name:   "empty checkpoints",
			files:  map[string]string{points: "", info: good.info},
			wantIs: errEmpty,
		},
		{
			name: "checkpoints cut in a line",
			files: map[string]string{
				points: good.checkpoints[:len(good.checkpoints)-3], info: good.info,
			},
			wantIs: errCutLine,
		},
		{
			name: "checkpoints cut after a line",
			files: map[string]string{
				points: "backup_type = full-backuped\nfrom_lsn = 0\n", info: good.info,
			},
		},
		{
			name: "one line of checkpoints",
			files: map[string]string{
				points: "backup_type = full-backuped\n", info: good.info,
			},
		},
		{
			name: "damaged key",
			files: map[string]string{
				points: strings.Replace(good.checkpoints, "to_lsn", "to_lxn", 1),
				info:   good.info,
			},
		},
		{
			name: "damaged number",
			files: map[string]string{
				points: strings.Replace(good.checkpoints, "to_lsn = 2", "to_lsn = x", 1),
				info:   good.info,
			},
		},
		{
			name:   "incremental copy",
			files:  map[string]string{points: typed("incremental"), info: good.info},
			wantIs: errIncremental,
		},
		{
			name:   "another type of the copy",
			files:  map[string]string{points: typed("full-cloned"), info: good.info},
			wantIs: ErrUnsupported,
		},
		{
			name: "no-break space before the equals sign",
			files: map[string]string{
				points: edited("backup_type =", "backup_type\u00a0="), info: good.info,
			},
		},
		{
			name: "no-break space after the equals sign",
			files: map[string]string{
				points: edited("backup_type = ", "backup_type =\u00a0"), info: good.info,
			},
		},
		{
			name: "no-break space at the end of the type",
			files: map[string]string{
				points: typed("full-backuped\u00a0"), info: good.info,
			},
			wantIs: ErrUnsupported,
		},
		{
			name: "no-break space in from_lsn",
			files: map[string]string{
				points: edited("from_lsn = ", "from_lsn\u00a0= "), info: good.info,
			},
		},
		{
			name: "em space in to_lsn",
			files: map[string]string{
				points: edited("to_lsn = ", "to_lsn =\u2003"), info: good.info,
			},
		},
		{
			name: "tabs for spaces",
			files: map[string]string{
				points: strings.ReplaceAll(good.checkpoints, " ", "\t"), info: good.info,
			},
			pass: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Verify(context.Background(), KindMySQLBackup, copyWith(t, tt.files))
			if tt.pass {
				if err != nil {
					t.Errorf("Verify() error = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Verify() error = nil")
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Verify() error = %v, want %v", err, tt.wantIs)
			}
			if tt.wantIs == nil && errors.Is(err, ErrUnsupported) {
				t.Errorf("Verify() error = %v, want no %v", err, ErrUnsupported)
			}
		})
	}
}

func TestVerify_mysqlBackupLink(t *testing.T) {
	good := copySamples[0]
	dir := copyWith(t, map[string]string{"xtrabackup_info": good.info})
	target := writeFile(t, []byte(good.checkpoints))
	if err := os.Symlink(target, filepath.Join(dir, "xtrabackup_checkpoints")); err != nil {
		t.Fatal(err)
	}
	if err := Verify(context.Background(), KindMySQLBackup, dir); err == nil {
		t.Error("Verify() error = nil, want one of a symbolic link")
	}
}

func TestVerify_mysqlBinlog(t *testing.T) {
	const on = "binlog: 'on'\nfile: binlog.000003\nposition: 157\n"
	tests := []struct {
		name    string
		text    string
		wantErr bool
		wantIs  error
	}{
		{name: "on", text: on},
		{name: "on with GTID", text: on + "gtid: 0-1-3\n"},
		{name: "off", text: "binlog: 'off'\n"},
		{name: "empty", wantErr: true, wantIs: errEmpty},
		{name: "cut line", text: on[:len(on)-2], wantErr: true, wantIs: errCutLine},
		{
			name: "no position", text: "binlog: 'on'\nfile: binlog.000003\n",
			wantErr: true, wantIs: errBinlog,
		},
		{
			name: "no file", text: "binlog: 'on'\nposition: 157\n",
			wantErr: true, wantIs: errBinlog,
		},
		{
			name: "zero position", text: "binlog: 'on'\nfile: binlog.000003\nposition: 0\n",
			wantErr: true, wantIs: errBinlog,
		},
		{
			name: "off with a file", text: "binlog: 'off'\nfile: binlog.000003\n",
			wantErr: true, wantIs: errBinlog,
		},
		{
			name: "another value", text: "binlog: maybe\n",
			wantErr: true, wantIs: errBinlog,
		},
		{
			name: "position is no number", text: strings.Replace(on, "157", "x57", 1),
			wantErr: true,
		},
		{name: "no YAML", text: "binlog: 'on\n", wantErr: true},
		{name: "no mapping", text: "binlog\n", wantErr: true},
		{
			name: "another field", text: on + "server: 1\n",
			wantErr: true, wantIs: ErrUnsupported,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFile(t, []byte(tt.text))
			err := Verify(context.Background(), KindMySQLBinlog, path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Verify() error = %v, want %v", err, tt.wantIs)
			}
			if tt.wantIs == nil && errors.Is(err, ErrUnsupported) {
				t.Errorf("Verify() error = %v, want no %v", err, ErrUnsupported)
			}
		})
	}
}

func TestVerify_mysqlCanceled(t *testing.T) {
	good := copySamples[0]
	paths := map[string]string{
		KindMySQLPlain:    sample("mysql-8.4.sql"),
		KindMySQLGlobals:  sample("mysql-8.4-globals.sql"),
		KindMySQLXbstream: writeFile(t, streamSample(t, "percona-8.4.stream")),
		KindMySQLMbstream: writeFile(t, streamSample(t, "mariadb-11.8.stream")),
		KindMySQLBackup: copyWith(t, map[string]string{
			"xtrabackup_checkpoints": good.checkpoints, "xtrabackup_info": good.info,
		}),
		KindMySQLBinlog: writeFile(t, []byte("binlog: 'off'\n")),
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for kind, path := range paths {
		t.Run(kind, func(t *testing.T) {
			if err := Verify(ctx, kind, path); !errors.Is(err, context.Canceled) {
				t.Errorf("Verify() error = %v, want %v", err, context.Canceled)
			}
		})
	}
}

func TestArtifacts_mysql(t *testing.T) {
	dumps := []File{
		dir("h/s", 1), file("h/s/_globals.sql", 1, 1), file("h/s/app.sql", 2, 1),
		file("h/s/app.sql.part", 3, 1), file("h/s/binlog_status.yaml", 4, 1),
		dir("h/s/sub", 1), file("h/s/sub/x.sql", 5, 1),
	}
	dumpsWant := []string{
		"h/s/_globals.sql mysql-globals 1", "h/s/app.sql mysql-plain 2",
		"h/s/app.sql.part unknown 3", "h/s/binlog_status.yaml mysql-binlog 4",
		"h/s/sub/x.sql unknown 5",
	}
	copies := []File{
		dir("h/s", 1), dir("h/s/.backup.old", 1), file("h/s/.backup.old/ibdata1", 1, 1),
		dir("h/s/backup", 1), dir("h/s/backup/db", 1), file("h/s/backup/db/t.sql", 2, 1),
		file("h/s/backup/xtrabackup_info", 3, 1), file("h/s/backup.mbstream", 4, 1),
		dir("h/s/backup.part", 1), file("h/s/backup.part/ibdata1", 5, 1),
		file("h/s/backup.xbstream", 6, 1), file("h/s/backup.xbstream.part", 7, 1),
		file("h/s/binlog_status.yaml", 8, 1),
	}
	copiesWant := []string{
		"h/s/.backup.old/ibdata1 unknown 1", "h/s/backup mysql-backup 5",
		"h/s/backup.mbstream mysql-mbstream 4", "h/s/backup.part/ibdata1 unknown 5",
		"h/s/backup.xbstream mysql-xbstream 6", "h/s/backup.xbstream.part unknown 7",
		"h/s/binlog_status.yaml mysql-binlog 8",
	}
	tests := []struct {
		sourceType string
		files      []File
		want       []string // path, kind and size of each artifact
	}{
		{sourceType: "mysqldump", files: dumps, want: dumpsWant},
		{sourceType: "mariadb-dump", files: dumps, want: dumpsWant},
		{sourceType: "xtrabackup", files: copies, want: copiesWant},
		{sourceType: "mariadb-backup", files: copies, want: copiesWant},
	}
	for _, tt := range tests {
		t.Run(tt.sourceType, func(t *testing.T) {
			var got []string
			for _, a := range Artifacts(tt.files, typesOf(map[string]string{
				"h/s": tt.sourceType,
			})) {
				got = append(got, fmt.Sprintf("%s %s %d", a.Path, a.Kind, a.Size))
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Artifacts() = %q, want %q", got, tt.want)
			}
		})
	}
}
