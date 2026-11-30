package main

import (
	"testing"
	"time"
)

func TestLoopback(t *testing.T) {
	for a, ok := range map[string]bool{"127.0.0.1:1": true, "[::1]:1": true, "0.0.0.0:1": false, ":1": false,
		"192.168.1.2:1": false, "localhost:1": false, "[::]:1": false} {
		if (loopback(a) == nil) != ok {
			t.Errorf("%s: want ok=%v", a, ok)
		}
	}
}

// Only gVisor measured refill contention, so only it waits by default.
func TestDefaultRefillDelay(t *testing.T) {
	for rt, want := range map[string]time.Duration{"runsc": 2 * time.Second, "runc": 0, "crun": 0} {
		if got := defaultRefillDelay(rt); got != want {
			t.Errorf("%s: %v, want %v", rt, got, want)
		}
	}
}
