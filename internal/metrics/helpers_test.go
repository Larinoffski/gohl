package metrics

import (
	"testing"

	dto "github.com/prometheus/client_model/go"
)

// find returns the metric of a family whose labels are exactly want, or nil.
func find(t *testing.T, m *Metrics, name string, want map[string]string) *dto.Metric {
	t.Helper()
	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
	next:
		for _, metric := range f.GetMetric() {
			if len(metric.GetLabel()) != len(want) {
				continue
			}
			for _, l := range metric.GetLabel() {
				if want[l.GetName()] != l.GetValue() {
					continue next
				}
			}
			return metric
		}
	}
	return nil
}

// value is the value of a counter or gauge; 0 and a failed test when the series is missing.
func value(t *testing.T, m *Metrics, name string, labels map[string]string) float64 {
	t.Helper()
	metric := find(t, m, name, labels)
	if metric == nil {
		t.Errorf("series %s%v does not exist", name, labels)
		return 0
	}
	if metric.Counter != nil {
		return metric.Counter.GetValue()
	}
	return metric.Gauge.GetValue()
}

func histogramCount(t *testing.T, m *Metrics, name string, labels map[string]string) uint64 {
	t.Helper()
	metric := find(t, m, name, labels)
	if metric == nil {
		t.Errorf("series %s%v does not exist", name, labels)
		return 0
	}
	return metric.Histogram.GetSampleCount()
}

func histogramSum(t *testing.T, m *Metrics, name string) float64 {
	t.Helper()
	metric := find(t, m, name, nil)
	if metric == nil {
		t.Errorf("series %s does not exist", name)
		return 0
	}
	return metric.Histogram.GetSampleSum()
}
