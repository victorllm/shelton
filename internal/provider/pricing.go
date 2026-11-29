package provider

import (
	"fmt"
	"math"

	"shelton/internal/model"
)

// Pricing is a per-million-token price table. Providers report cache reads
// and writes as subsets of the input count; billable input is the remainder.
type Pricing struct {
	InputPerMillion      float64 `json:"input_per_million" yaml:"input_per_million"`
	OutputPerMillion     float64 `json:"output_per_million" yaml:"output_per_million"`
	CacheReadPerMillion  float64 `json:"cache_read_per_million" yaml:"cache_read_per_million"`
	CacheWritePerMillion float64 `json:"cache_write_per_million" yaml:"cache_write_per_million"`
}

// Validate rejects negative prices and non-finite values.
func (p Pricing) Validate() error {
	values := []struct {
		name  string
		value float64
	}{
		{"input_per_million", p.InputPerMillion},
		{"output_per_million", p.OutputPerMillion},
		{"cache_read_per_million", p.CacheReadPerMillion},
		{"cache_write_per_million", p.CacheWritePerMillion},
	}
	for _, item := range values {
		if math.IsNaN(item.value) || math.IsInf(item.value, 0) || item.value < 0 {
			return model.NewError(model.CodeInvalidInput, "pricing.validate",
				fmt.Sprintf("%s must be a non-negative finite number", item.name))
		}
	}
	return nil
}

// Estimate returns the estimated cost in USD for one usage sample. Cache
// tokens are subtracted from the input count before applying the input price;
// providers include them in the prompt token total. The result is never
// negative and is rounded to the nearest micro-dollar to keep session totals
// stable across repeated aggregation.
func (p Pricing) Estimate(usage model.Usage) float64 {
	input := usage.InputTokens - usage.CacheReadTokens - usage.CacheWriteTokens
	if input < 0 {
		input = 0
	}
	cost := (float64(input)*p.InputPerMillion +
		float64(usage.CacheReadTokens)*p.CacheReadPerMillion +
		float64(usage.CacheWriteTokens)*p.CacheWritePerMillion +
		float64(usage.OutputTokens)*p.OutputPerMillion) / 1e6
	if math.IsNaN(cost) || math.IsInf(cost, 0) || cost <= 0 {
		return 0
	}
	return math.Round(cost*1e6) / 1e6
}
