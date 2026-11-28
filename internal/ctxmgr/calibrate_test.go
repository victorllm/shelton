package ctxmgr

import "testing"

func TestCalibratorScalesWithObservedUsage(t *testing.T) {
	var calibrator Calibrator
	if got := calibrator.Scale(100); got != 100 {
		t.Fatalf("unobserved Scale() = %d, want 100", got)
	}
	calibrator.Observe(100, 200)
	if ratio, samples := calibrator.Ratio(); ratio != 2 || samples != 1 {
		t.Fatalf("ratio = %v samples = %d, want 2/1", ratio, samples)
	}
	if got := calibrator.Scale(100); got != 200 {
		t.Fatalf("calibrated Scale() = %d, want 200", got)
	}
	// Smoothing moves halfway toward the next observation.
	calibrator.Observe(100, 300)
	if got, want := calibrator.Scale(100), 250; got != want {
		t.Fatalf("smoothed Scale() = %d, want %d", got, want)
	}
}

func TestCalibratorClampsAndIgnoresInvalid(t *testing.T) {
	var calibrator Calibrator
	calibrator.Observe(0, 10)
	calibrator.Observe(10, 0)
	calibrator.Observe(-1, -1)
	if got := calibrator.Scale(100); got != 100 {
		t.Fatalf("Scale() = %d, want raw estimate", got)
	}

	calibrator.Observe(100, 10000)
	if ratio, _ := calibrator.Ratio(); ratio != calibrationMaxRatio {
		t.Fatalf("ratio = %v, want clamp %v", ratio, calibrationMaxRatio)
	}
	if got := calibrator.Scale(100); got != 400 {
		t.Fatalf("Scale() = %d, want 400", got)
	}

	// A provider that appears cheaper must not lower the safety floor.
	var cheaper Calibrator
	cheaper.Observe(100, 10)
	if got := cheaper.Scale(100); got != 100 {
		t.Fatalf("cheap Scale() = %d, want raw 100", got)
	}
}
