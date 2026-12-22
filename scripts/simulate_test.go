package main

import (
	"reflect"
	"testing"
)

func TestLatency(t *testing.T) {
	if latency(nil) != nil {
		t.Fatal("empty sample must not report zero latency")
	}
	samples := make([]int64, 100)
	for i := range samples {
		samples[i] = int64(100 - i)
	}
	if got := latency(samples); !reflect.DeepEqual(got, []int64{50, 95, 100}) {
		t.Fatalf("p50/p95/max: %v", got)
	}
}
