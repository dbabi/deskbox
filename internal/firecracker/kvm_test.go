package firecracker

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// node is a stat of a device node, as os.Stat gives one.
type node struct {
	mode os.FileMode
	gid  uint32
}

func (n node) Name() string       { return "kvm" }
func (n node) Size() int64        { return 0 }
func (n node) Mode() os.FileMode  { return n.mode }
func (n node) ModTime() time.Time { return time.Time{} }
func (n node) IsDir() bool        { return false }
func (n node) Sys() any           { return &syscall.Stat_t{Gid: n.gid} }

// The VMM gets /dev/kvm's group only if it is not root's and may open the device read-write.
func TestKVMGroup(t *testing.T) {
	dev := os.ModeDevice | os.ModeCharDevice
	for _, c := range []struct {
		n  node
		ok bool
	}{
		{node{dev | 0o660, 993}, true},
		{node{dev | 0o666, 993}, true},
		{node{dev | 0o660, 0}, false}, // root:root, as with no udev rule for kvm
		{node{dev | 0o666, 0}, false},
		{node{dev | 0o640, 993}, false},
		{node{dev | 0o600, 993}, false},
	} {
		gid, err := kvmGroup(c.n)
		if (err == nil) != c.ok || c.ok && gid != c.n.gid {
			t.Errorf("mode %v gid %d: %d %v", c.n.mode, c.n.gid, gid, err)
		}
	}
	if _, err := kvmGroup(dirInfo{}); err == nil {
		t.Error("a stat with no owner accepted")
	}
}

type dirInfo struct{ node }

func (dirInfo) Sys() any { return nil }
