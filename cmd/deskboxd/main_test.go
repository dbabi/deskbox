package main

import "testing"

func TestLoopback(t *testing.T) {
	for a, ok := range map[string]bool{"127.0.0.1:1": true, "[::1]:1": true, "0.0.0.0:1": false, ":1": false,
		"192.168.1.2:1": false, "localhost:1": false, "[::]:1": false} {
		if (loopback(a) == nil) != ok {
			t.Errorf("%s: want ok=%v", a, ok)
		}
	}
}

func TestCPUCap(t *testing.T) {
	for cpus, ok := range map[float64]bool{0: true, 1.5: true, 4: true, 4.01: false, 64: false} {
		if err := cpuCap(cpus, 4); (err == nil) != ok {
			t.Errorf("--cpus %v on 4 CPUs: %v, want ok=%v", cpus, err, ok)
		}
	}
}
