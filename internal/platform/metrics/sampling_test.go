package metrics

import (
	"context"
	"errors"
	"testing"
	"time"
)

func sampleValue(t *testing.T, m *Registry, name string) float64 {
	t.Helper()
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == name {
			return family.Metric[0].GetGauge().GetValue()
		}
	}
	t.Fatalf("missing %s", name)
	return 0
}

func sampleCounter(t *testing.T, m *Registry, name string) float64 {
	t.Helper()
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == name {
			return family.Metric[0].GetCounter().GetValue()
		}
	}
	t.Fatalf("missing %s", name)
	return 0
}

func TestAFailedSampleKeepsTheLastValueAndItsAge(t *testing.T) {
	m := New()
	reads, failing := 0, false
	m.WatchGauge("test_depth", "Test depth.", func(context.Context) (float64, error) {
		reads++
		if failing {
			return 0, errors.New("database unavailable")
		}
		return 5, nil
	})
	m.sampleOnce(context.Background())
	if reads != 1 || sampleValue(t, m, "test_depth") != 5 {
		t.Fatal("gauge not sampled once")
	}
	m.lastSample = time.Now().Add(-time.Hour)
	failing = true
	m.sampleOnce(context.Background())
	if sampleValue(t, m, "misty_metrics_sample_age_seconds") < 3600 {
		t.Fatal("failed sample marked fresh")
	}
	if sampleValue(t, m, "test_depth") != 5 {
		t.Fatal("failure erased last successful sample")
	}
	if failures := sampleCounter(t, m, "misty_metrics_sample_failures_total"); failures != 1 {
		t.Fatalf("failed samples counted %v, want 1", failures)
	}
	failing = false
	m.sampleOnce(context.Background())
	if sampleValue(t, m, "misty_metrics_sample_age_seconds") > 1 {
		t.Fatal("successful sample did not refresh age")
	}
}
