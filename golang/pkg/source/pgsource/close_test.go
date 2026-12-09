// cspell:ignore pgsource

package pgsource

import (
	"errors"
	"reflect"
	"testing"

	"github.com/megalomania428/mega-doub/pkg/source"
)

func TestCloseTunnel(t *testing.T) {
	errRun := errors.New("run")
	errClose := errors.New("close")
	tests := []struct {
		name         string
		cerr         error
		err          error
		wantErr      string
		wantWarnings []string
	}{
		{name: "closed"},
		{name: "closed after error", err: errRun, wantErr: "run"},
		{name: "failed close after success", cerr: errClose,
			wantWarnings: []string{"close tunnel: close"}},
		{name: "failed close after error", cerr: errClose, err: errRun,
			wantErr: "run\nclose tunnel: close"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := &source.Report{}
			// Open passes no report after a failed step, Run passes its named result.
			var rp **source.Report
			if tt.err == nil {
				rp = &report
			}
			err := tt.err
			closeTunnel(tt.cerr, rp, &err)
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if gotErr != tt.wantErr {
				t.Errorf("error = %q, want %q", gotErr, tt.wantErr)
			}
			if tt.err != nil && !errors.Is(err, tt.err) {
				t.Errorf("error %v does not wrap %v", err, tt.err)
			}
			if tt.cerr != nil && tt.err != nil && !errors.Is(err, tt.cerr) {
				t.Errorf("error %v does not wrap %v", err, tt.cerr)
			}
			if !reflect.DeepEqual(report.Warnings, tt.wantWarnings) {
				t.Errorf("warnings = %q, want %q", report.Warnings, tt.wantWarnings)
			}
		})
	}
}
