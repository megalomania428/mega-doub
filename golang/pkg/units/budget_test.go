package units

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseBudget(t *testing.T) {
	type args struct {
		s string
	}
	tests := []struct {
		name    string
		args    args
		want    Budget
		wantErr string
	}{
		{name: "bytes", args: args{s: "100"}, want: Budget{Kind: BudgetSize, Value: 100}},
		{name: "zero size", args: args{s: "0"}, want: Budget{Kind: BudgetSize}},
		{name: "M suffix", args: args{s: "256M"}, want: Budget{Kind: BudgetSize,
			Value: 256 << 20}},
		{name: "whole revision", args: args{s: "-1"}, want: Budget{Kind: BudgetAll}},
		{name: "whole percent", args: args{s: "5%"}, want: Budget{Kind: BudgetShare,
			Value: 500}},
		{name: "one decimal", args: args{s: "0.5%"}, want: Budget{Kind: BudgetShare,
			Value: 50}},
		{name: "two decimals", args: args{s: "0.25%"}, want: Budget{Kind: BudgetShare,
			Value: 25}},
		{name: "trailing zero", args: args{s: "5.50%"}, want: Budget{Kind: BudgetShare,
			Value: 550}},
		{name: "hundred percent", args: args{s: "100%"}, want: Budget{Kind: BudgetShare,
			Value: 10000}},
		{name: "above hundred percent", args: args{s: "150%"},
			want: Budget{Kind: BudgetShare, Value: 15000}},
		{name: "zero percent", args: args{s: "0%"}, want: Budget{Kind: BudgetShare}},
		{name: "three decimals", args: args{s: "0.125%"}, wantErr: "want a size"},
		{name: "no digits before the point", args: args{s: ".5%"}, wantErr: "want a size"},
		{name: "no digits after the point", args: args{s: "5.%"}, wantErr: "want a size"},
		{name: "negative percent", args: args{s: "-1%"}, wantErr: "want a size"},
		{name: "percent alone", args: args{s: "%"}, wantErr: "want a size"},
		{name: "space before percent", args: args{s: "5 %"}, wantErr: "want a size"},
		{name: "fraction of a size", args: args{s: "1.5G"}, wantErr: "want a size"},
		{name: "other negative", args: args{s: "-2"}, wantErr: "want a size"},
		{name: "negative size", args: args{s: "-1K"}, wantErr: "want a size"},
		{name: "empty", args: args{s: ""}, wantErr: "want a size"},
		{name: "size overflow", args: args{s: "8388608T"},
			wantErr: "exceeds 9223372036854775807 bytes"},
		{name: "percent overflow", args: args{s: "92233720368547758.08%"},
			wantErr: "the percentage is too large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseBudget(tt.args.s)
			if tt.wantErr != "" {
				// The value is named once, so a caller can drop it from the message.
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) ||
					strings.Count(err.Error(), `"`+tt.args.s+`"`) != 1 {
					t.Errorf("ParseBudget() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseBudget() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ParseBudget() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBudget_String(t *testing.T) {
	tests := []struct {
		name string
		b    Budget
		want string
	}{
		{name: "zero size", b: Budget{Kind: BudgetSize}, want: "0"},
		{name: "bytes", b: Budget{Kind: BudgetSize, Value: 100}, want: "100"},
		{name: "M suffix", b: Budget{Kind: BudgetSize, Value: 256 << 20}, want: "256M"},
		{name: "whole revision", b: Budget{Kind: BudgetAll}, want: "-1"},
		{name: "whole percent", b: Budget{Kind: BudgetShare, Value: 500}, want: "5%"},
		{name: "one decimal", b: Budget{Kind: BudgetShare, Value: 550}, want: "5.5%"},
		{name: "two decimals", b: Budget{Kind: BudgetShare, Value: 25}, want: "0.25%"},
		{name: "five hundredths", b: Budget{Kind: BudgetShare, Value: 5}, want: "0.05%"},
		{name: "zero percent", b: Budget{Kind: BudgetShare}, want: "0%"},
		{name: "hundred percent", b: Budget{Kind: BudgetShare, Value: 10000}, want: "100%"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.b.String()
			if got != tt.want {
				t.Errorf("Budget.String() = %q, want %q", got, tt.want)
			}
			back, err := ParseBudget(got)
			if err != nil || back != tt.b {
				t.Errorf("ParseBudget(%q) = %v, %v, want %v", got, back, err, tt.b)
			}
		})
	}
}
