package run

import "testing"

func TestSummary_Failed(t *testing.T) {
	type fields struct {
		Targets []TargetResult
	}
	tests := []struct {
		name   string
		fields fields
		want   bool
	}{
		{name: "no targets"},
		{
			name: "all ok",
			fields: fields{Targets: []TargetResult{{
				Name: "a", State: StateOK, Sources: []SourceResult{{ID: "s", State: StateOK}},
			}}},
		},
		{
			name: "skipped and interrupted",
			fields: fields{Targets: []TargetResult{
				{Name: "a", State: StateSkipped, Sources: []SourceResult{
					{ID: "s", State: StateSkipped},
				}},
				{Name: "b", State: StateInterrupted, Sources: []SourceResult{
					{ID: "s", State: StateInterrupted},
				}},
			}},
		},
		{
			name: "failed source",
			fields: fields{Targets: []TargetResult{{
				Name: "a", State: StateOK, Sources: []SourceResult{
					{ID: "s1", State: StateOK}, {ID: "s2", State: StateFailed},
				},
			}}},
			want: true,
		},
		{
			name: "failed target without sources",
			fields: fields{Targets: []TargetResult{
				{Name: "a", State: StateOK},
				{Name: "b", State: StateFailed},
			}},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Summary{Targets: tt.fields.Targets}
			if got := s.Failed(); got != tt.want {
				t.Errorf("Summary.Failed() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSummary_Interrupted(t *testing.T) {
	type fields struct {
		interrupted bool
	}
	tests := []struct {
		name   string
		fields fields
		want   bool
	}{
		{name: "complete"},
		{name: "interrupted", fields: fields{interrupted: true}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Summary{interrupted: tt.fields.interrupted}
			if got := s.Interrupted(); got != tt.want {
				t.Errorf("Summary.Interrupted() = %v, want %v", got, tt.want)
			}
		})
	}
}
