package provider

import (
	"math"
	"testing"

	"shelton/internal/model"
)

func TestPricingEstimate(t *testing.T) {
	pricing := Pricing{
		InputPerMillion:      3,
		OutputPerMillion:     15,
		CacheReadPerMillion:  0.3,
		CacheWritePerMillion: 3.75,
	}
	tests := []struct {
		name  string
		usage model.Usage
		want  float64
	}{
		{
			name:  "input and output only",
			usage: model.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000},
			want:  18,
		},
		{
			name: "cache tokens are billed separately and excluded from input",
			usage: model.Usage{
				InputTokens:      1_000_000,
				OutputTokens:     1_000_000,
				CacheReadTokens:  400_000,
				CacheWriteTokens: 100_000,
			},
			// (1M-400k-100k)*3 + 400k*0.3 + 100k*3.75 + 1M*15, per million
			want: 1.5 + 0.12 + 0.375 + 15,
		},
		{
			name:  "zero usage",
			usage: model.Usage{},
			want:  0,
		},
		{
			name: "cache counters larger than input clamp to zero input",
			usage: model.Usage{
				InputTokens:     100,
				CacheReadTokens: 500,
				OutputTokens:    1_000_000,
			},
			// Clamped billable input is 0; the 500 cache-read tokens still bill.
			want: 15.00015,
		},
		{
			name:  "micro-dollar precision",
			usage: model.Usage{InputTokens: 1},
			want:  0.000003,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := pricing.Estimate(test.usage)
			if math.Abs(got-test.want) > 1e-9 {
				t.Errorf("Estimate() = %f, want %f", got, test.want)
			}
		})
	}
}

func TestPricingValidate(t *testing.T) {
	valid := Pricing{InputPerMillion: 1, OutputPerMillion: 2}
	if err := valid.Validate(); err != nil {
		t.Errorf("Validate() valid = %v", err)
	}
	for name, pricing := range map[string]Pricing{
		"negative input":  {InputPerMillion: -1},
		"negative output": {OutputPerMillion: -1},
		"negative cache":  {CacheReadPerMillion: -1},
		"not a number":    {InputPerMillion: math.NaN()},
		"infinite output": {OutputPerMillion: math.Inf(1)},
		"negative write":  {CacheWritePerMillion: -0.1},
	} {
		if err := pricing.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want error", name)
		}
	}
}

func TestModelInfoEstimateCost(t *testing.T) {
	usage := model.Usage{InputTokens: 2_000_000, OutputTokens: 500_000}
	unpriced := ModelInfo{}
	if got := unpriced.EstimateCost(usage); got != 0 {
		t.Errorf("unpriced EstimateCost() = %f, want 0", got)
	}
	priced := ModelInfo{Pricing: &Pricing{InputPerMillion: 2, OutputPerMillion: 10}}
	want := 2_000_000.0*2/1e6 + 500_000.0*10/1e6
	if got := priced.EstimateCost(usage); math.Abs(got-want) > 1e-9 {
		t.Errorf("EstimateCost() = %f, want %f", got, want)
	}
}
