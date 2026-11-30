package main

import "testing"

func TestSummarize(t *testing.T) {
	s := summarize([]float64{5, 1, 3, 2, 4})
	if s.N != 5 || s.Min != 1 || s.Max != 5 || s.P50 != 3 || s.P95 != 5 || s.Runs[0] != 5 {
		t.Fatalf("%+v", s)
	}
	if s := summarize(nil); s.N != 0 || s.Runs != nil {
		t.Fatal("empty")
	}
}
