package ctxmgr

import (
	"math"
	"sync"
)

// Calibrator corrects the heuristic token estimate with provider-reported
// usage. The estimate remains the preflight source; observed usage only scales
// it, so a provider that reports prompt tokens differently (formatting, cached
// prefixes, tool schemas) gradually corrects the budget.
//
// The ratio is clamped and smoothed to avoid one anomalous call swinging the
// threshold far in either direction.
type Calibrator struct {
	mu    sync.Mutex
	ratio float64
	seen  int
}

const (
	calibrationMinRatio  = 0.5
	calibrationMaxRatio  = 4.0
	calibrationSmoothing = 0.5
)

// Observe records one estimated/actual input-token pair. Non-positive values
// are ignored because some endpoints omit usage or report cached prefixes
// separately.
func (c *Calibrator) Observe(estimated, actual int) {
	if c == nil || estimated <= 0 || actual <= 0 {
		return
	}
	observed := float64(actual) / float64(estimated)
	if observed < calibrationMinRatio {
		observed = calibrationMinRatio
	}
	if observed > calibrationMaxRatio {
		observed = calibrationMaxRatio
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == 0 {
		c.ratio = observed
	} else {
		c.ratio = c.ratio*(1-calibrationSmoothing) + observed*calibrationSmoothing
	}
	c.seen++
}

// Scale returns the calibrated estimate. Before the first observation it
// returns the raw heuristic unchanged.
func (c *Calibrator) Scale(estimated int) int {
	if c == nil || estimated <= 0 {
		return estimated
	}
	c.mu.Lock()
	ratio := c.ratio
	seen := c.seen
	c.mu.Unlock()
	if seen == 0 || ratio <= 0 {
		return estimated
	}
	scaled := int(math.Ceil(float64(estimated) * ratio))
	if scaled < estimated {
		// Underestimating is the dangerous direction for context overflow.
		// The heuristic already counts non-ASCII conservatively, so keep the
		// raw estimate as a floor even when the provider appears cheaper.
		return estimated
	}
	return scaled
}

// Ratio returns the current calibration ratio and sample count for diagnostics
// and tests.
func (c *Calibrator) Ratio() (float64, int) {
	if c == nil {
		return 1, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ratio, c.seen
}
