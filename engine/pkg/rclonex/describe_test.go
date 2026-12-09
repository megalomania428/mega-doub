// cspell:ignore digistorage koofr sftp storj tardigrade

package rclonex

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestBackends(t *testing.T) {
	tests := []struct {
		name    string
		backend string
		want    bool
	}{
		{name: "s3", backend: "s3", want: true},
		{name: "sftp", backend: "sftp", want: true},
		{name: "koofr", backend: "koofr", want: true},
		{name: "memory", backend: "memory", want: true},
		{name: "local", backend: "local", want: true},
		{name: "unknown", backend: "no-such-backend", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Backends()[tt.backend]
			if ok != tt.want {
				t.Fatalf("Backends()[%q] found = %v, want %v", tt.backend, ok, tt.want)
			}
			if ok && (got.Name != tt.backend || len(got.Options) == 0) {
				t.Errorf("Backends()[%q] = %+v, want the name and the options",
					tt.backend, got)
			}
		})
	}
}

// storj has the alias tardigrade, and fs.Register adds a separate entry for each alias.
func TestBackends_alias(t *testing.T) {
	all := Backends()
	alias, ok := all["tardigrade"]
	if !ok {
		t.Fatal(`Backends()["tardigrade"] not found, want the entry of the alias`)
	}
	if alias.Name != "tardigrade" {
		t.Errorf("Backends()[tardigrade].Name = %q, want tardigrade", alias.Name)
	}
	names := func(b Backend) []string {
		var result []string
		for _, option := range b.Options {
			result = append(result, option.Name)
		}
		return result
	}
	got, want := names(alias), names(all["storj"])
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("option names of tardigrade = %q, want those of storj %q", got, want)
	}
}

func TestBackend_Lookup(t *testing.T) {
	type args struct {
		name string
	}
	tests := []struct {
		name    string
		backend string
		args    args
		want    []Option
	}{
		{
			name:    "a repeat for each provider",
			backend: "koofr",
			args:    args{name: "password"},
			want: []Option{
				{Name: "password", Provider: "koofr", Required: true, IsPassword: true},
				{Name: "password", Provider: "digistorage", Required: true, IsPassword: true},
				{Name: "password", Provider: "other", Required: true, IsPassword: true},
			},
		},
		{
			name:    "password",
			backend: "sftp",
			args:    args{name: "pass"},
			want:    []Option{{Name: "pass", IsPassword: true}},
		},
		{
			name:    "password and sensitive",
			backend: "sftp",
			args:    args{name: "key_file_pass"},
			want:    []Option{{Name: "key_file_pass", IsPassword: true, Sensitive: true}},
		},
		{
			name:    "required and sensitive",
			backend: "sftp",
			args:    args{name: "host"},
			want:    []Option{{Name: "host", Required: true, Sensitive: true}},
		},
		{
			name:    "sensitive",
			backend: "sftp",
			args:    args{name: "key_pem"},
			want:    []Option{{Name: "key_pem", Sensitive: true}},
		},
		{
			name:    "a default",
			backend: "memory",
			args:    args{name: "discard"},
			want:    []Option{{Name: "discard", Default: "false", Advanced: true}},
		},
		{
			name:    "unknown option",
			backend: "local",
			args:    args{name: "no_such_option"},
			want:    nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := Backends()[tt.backend]
			got := b.Lookup(tt.args.name)
			if !slices.Equal(got, tt.want) || (got == nil) != (tt.want == nil) {
				t.Errorf("Backend.Lookup(%q) of %s = %+v, want %+v", tt.args.name,
					tt.backend, got, tt.want)
			}
		})
	}
}

// The default of user of sftp is the user of the process, so only the flags are compared.
func TestBackend_Lookup_user(t *testing.T) {
	got := Backends()["sftp"].Lookup("user")
	if len(got) != 1 || got[0].Name != "user" || !got[0].Sensitive ||
		got[0].Required || got[0].IsPassword || got[0].Advanced {
		t.Errorf("Backend.Lookup(user) of sftp = %+v, want one sensitive option", got)
	}
}

// One option of s3 serves all its providers: the providers are a list in the option.
func TestBackend_Lookup_providers(t *testing.T) {
	got := Backends()["s3"].Lookup("region")
	if len(got) != 1 {
		t.Fatalf("Backend.Lookup(region) of s3 = %+v, want one option", got)
	}
	if providers := strings.Split(got[0].Provider, ","); !slices.Contains(providers, "AWS") {
		t.Errorf("providers of region of s3 = %q, want AWS among them", got[0].Provider)
	}
	secret := Backends()["s3"].Lookup("secret_access_key")
	if len(secret) != 1 || !secret[0].Sensitive {
		t.Errorf("Backend.Lookup(secret_access_key) of s3 = %+v, want one sensitive option",
			secret)
	}
}

func TestGlobalOptions(t *testing.T) {
	tests := []struct {
		name   string
		option string
		want   GlobalOption
		wantOK bool
	}{
		{
			name:   "int",
			option: "transfers",
			want:   GlobalOption{Block: "main", Name: "transfers", Type: "int", Default: "4"},
			wantOK: true,
		},
		{
			name:   "bool",
			option: "fast_list",
			want: GlobalOption{Block: "main", Name: "fast_list", Type: "bool",
				Default: "false"},
			wantOK: true,
		},
		{
			name:   "string",
			option: "partial_suffix",
			want: GlobalOption{Block: "main", Name: "partial_suffix", Type: "string",
				Default: ".partial"},
			wantOK: true,
		},
		{
			name:   "filter",
			option: "delete_excluded",
			want: GlobalOption{Block: "filter", Name: "delete_excluded", Type: "bool",
				Default: "false"},
			wantOK: true,
		},
		{name: "unknown", option: "no_such_option", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := GlobalOptions()[tt.option]
			if ok != tt.wantOK || got != tt.want {
				t.Errorf("GlobalOptions()[%q] = %+v, %v, want %+v, %v", tt.option, got, ok,
					tt.want, tt.wantOK)
			}
		})
	}
	for name, opt := range GlobalOptions() {
		if opt.Block != "main" && opt.Block != "filter" {
			t.Errorf("GlobalOptions()[%q] is in the block %q", name, opt.Block)
		}
	}
}

// The description is built once per process, so every call returns the same map.
func TestBackends_sameMap(t *testing.T) {
	first, second := Backends(), Backends()
	if reflect.ValueOf(first).UnsafePointer() != reflect.ValueOf(second).UnsafePointer() {
		t.Error("Backends() returned a new map on the second call, want the first one")
	}
}

func TestGlobalOptions_sameMap(t *testing.T) {
	first, second := GlobalOptions(), GlobalOptions()
	if reflect.ValueOf(first).UnsafePointer() != reflect.ValueOf(second).UnsafePointer() {
		t.Error("GlobalOptions() returned a new map on the second call, want the first one")
	}
}
