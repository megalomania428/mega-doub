// cspell:ignore bwlimit tpslimit

package rclone

import (
	"reflect"
	"testing"

	"github.com/rclone/rclone/fs"

	"github.com/megalomania428/mega-doub/engine/pkg/rclonex"
	"github.com/megalomania428/mega-doub/pkg/config"
)

// otherSource is a source of another type, which ProcessLimits leaves out.
type otherSource struct {
	config.SourceBase `yaml:",inline"`
}

func (s otherSource) Validate() []config.Problem {
	return nil
}

// flagged returns the rclone source with the flags.
func flagged(flags map[string]string) config.SourceConfig {
	return Config{SourceBase: base, Remote: Remote{Type: "memory"}, Flags: flags}
}

// targets returns the configuration with a target for each list of sources.
func targets(sources ...[]config.SourceConfig) *config.Config {
	c := &config.Config{}
	for _, s := range sources {
		c.Targets = append(c.Targets, config.Target{Sources: s})
	}
	return c
}

// warned returns the warnings at the paths with the value of the process.
func warned(value string, paths ...string) []config.Problem {
	var warnings []config.Problem
	for _, p := range paths {
		warnings = append(warnings, config.Problem{Path: p, Message: msgLimit + value})
	}
	return warnings
}

func TestProcessLimits(t *testing.T) {
	const (
		bw0    = "targets[0].sources[0].flags.bwlimit"
		bw1    = "targets[1].sources[0].flags.bwlimit"
		tps0   = "targets[0].sources[0].flags.tpslimit"
		tps1   = "targets[1].sources[0].flags.tpslimit"
		burst0 = "targets[0].sources[0].flags.tpslimit_burst"
		burst1 = "targets[1].sources[0].flags.tpslimit_burst"
	)
	tests := []struct {
		name         string
		c            *config.Config
		want         rclonex.Limits
		wantWarnings []config.Problem
	}{
		{
			name: "no rclone sources",
			c: targets([]config.SourceConfig{
				otherSource{SourceBase: config.SourceBase{Type: "other", ID: "x"}}}),
		},
		{
			name: "no limits",
			c:    targets([]config.SourceConfig{flagged(map[string]string{"transfers": "8"})}),
		},
		{
			name: "one source",
			c: targets([]config.SourceConfig{flagged(map[string]string{
				"bwlimit": "10M", "tpslimit": "5", "tpslimit_burst": "2"})}),
			want: rclonex.Limits{BwLimit: "10Mi", TPSLimit: "5", TPSLimitBurst: "2"},
		},
		{
			name: "two targets with different values",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "10M", "tpslimit": "5", "tpslimit_burst": "4"})},
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "1M", "tpslimit": "2.5", "tpslimit_burst": "8"})},
			),
			want: rclonex.Limits{BwLimit: "1Mi", TPSLimit: "2.5", TPSLimitBurst: "4"},
			wantWarnings: append(append(warned("1Mi", bw0, bw1),
				warned("2.5", tps0, tps1)...), warned("4", burst0, burst1)...),
		},
		{
			name: "same values",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "1M"})},
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "1024k"})},
			),
			want: rclonex.Limits{BwLimit: "1Mi"},
		},
		{
			name: "same value in different forms",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "1M"})},
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "Mon-10:00,1M"})},
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "Mon-10:00,1M Fri-10:00,1M"})},
			),
			want: rclonex.Limits{BwLimit: "1Mi"},
		},
		{
			name: "same timetable across the end of the week",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "Mon-10:00,1M Tue-10:00,2M Wed-10:00,1M"})},
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "Tue-10:00,2M Wed-10:00,1M"})},
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "Sun-00:00,1M Tue-10:00,2M Wed-10:00,1M"})},
			),
			want: rclonex.Limits{BwLimit: "Tue-10:00,2Mi Wed-10:00,1Mi"},
		},
		{
			name: "off and zero",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "off", "tpslimit": "0"})},
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "1M", "tpslimit": "3"})},
			),
			want:         rclonex.Limits{BwLimit: "1Mi", TPSLimit: "3"},
			wantWarnings: append(warned("1Mi", bw0, bw1), warned("3", tps0, tps1)...),
		},
		{
			name: "empty values are not set",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "", "tpslimit": ""})},
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "1M", "tpslimit": "2"})},
			),
			want: rclonex.Limits{BwLimit: "1Mi", TPSLimit: "2"},
		},
		{
			name: "empty value of a forbidden name",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{
					"dry_run": "", "bwlimit": "1M"})},
			),
			want: rclonex.Limits{BwLimit: "1Mi"},
		},
		{
			name: "all off",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "off"})},
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "0"})},
			),
		},
		{
			name: "timetables with different moments and directions",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "Mon-08:00,10M:1M Fri-18:00,off"})},
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "Wed-12:00,4M:2M Sat-00:00,off"})},
			),
			want: rclonex.Limits{BwLimit: "Mon-08:00,10Mi:1Mi Wed-12:00,4Mi:1Mi " +
				"Fri-18:00,4Mi:2Mi Sat-00:00,off"},
			wantWarnings: warned("Mon-08:00,10Mi:1Mi Wed-12:00,4Mi:1Mi "+
				"Fri-18:00,4Mi:2Mi Sat-00:00,off", bw0, bw1),
		},
		{
			name: "timetable under a constant",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "10M"})},
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "Mon-10:00,1M"})},
			),
			want:         rclonex.Limits{BwLimit: "1Mi"},
			wantWarnings: warned("1Mi", bw0, bw1),
		},
		{
			name: "source with a problem in its flags",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{
					"bwlimit": "1M", "dry_run": "true"})},
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "10M"})},
			),
			want: rclonex.Limits{BwLimit: "10Mi"},
		},
		{
			name: "two sources of one target",
			c: targets([]config.SourceConfig{
				flagged(map[string]string{"tpslimit_burst": "2"}),
				otherSource{SourceBase: config.SourceBase{Type: "other", ID: "x"}},
				flagged(map[string]string{"tpslimit_burst": "1"}),
			}),
			want: rclonex.Limits{TPSLimitBurst: "1"},
			wantWarnings: warned("1", burst0,
				"targets[0].sources[2].flags.tpslimit_burst"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotWarnings := ProcessLimits(tt.c)
			if got != tt.want {
				t.Errorf("ProcessLimits() = %+v, want %+v", got, tt.want)
			}
			if !reflect.DeepEqual(gotWarnings, tt.wantWarnings) {
				t.Errorf("ProcessLimits() warnings = %v, want %v", gotWarnings,
					tt.wantWarnings)
			}
		})
	}
}

func TestProcessLimits_exactBwLimit(t *testing.T) {
	const (
		bw0 = "targets[0].sources[0].flags.bwlimit"
		bw1 = "targets[1].sources[0].flags.bwlimit"
	)
	tests := []struct {
		name         string
		c            *config.Config
		wantBytes    fs.SizeSuffix
		wantWarnings []config.Problem
	}{
		{
			name: "values the rounded form cannot tell apart",
			c: targets(
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "1500000B"})},
				[]config.SourceConfig{flagged(map[string]string{"bwlimit": "1500001B"})},
			),
			wantBytes:    1500000,
			wantWarnings: warned("1500000B", bw0, bw1),
		},
		{
			name: "one source with a value that String rounds",
			c: targets([]config.SourceConfig{
				flagged(map[string]string{"bwlimit": "1500k"})}),
			wantBytes: 1536000,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotWarnings := ProcessLimits(tt.c)
			var table fs.BwTimetable
			if err := table.Set(got.BwLimit); err != nil {
				t.Fatalf("BwTimetable.Set(%q) error = %v", got.BwLimit, err)
			}
			if len(table) != 1 || table[0].Bandwidth.Tx != tt.wantBytes ||
				table[0].Bandwidth.Rx != tt.wantBytes {
				t.Errorf("ProcessLimits() BwLimit %q parses to %v, want %d bytes",
					got.BwLimit, table, tt.wantBytes)
			}
			if !reflect.DeepEqual(gotWarnings, tt.wantWarnings) {
				t.Errorf("ProcessLimits() warnings = %v, want %v", gotWarnings,
					tt.wantWarnings)
			}
		})
	}
}
