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
