//go:build !linux

package firecracker

import (
	"errors"
	"io"
)

// spawn needs Linux: KVM, cgroups and the clone flags that put the VMM in its cgroup and network namespace.
func spawn(string, []string, uint32, string, io.Writer) (wait, stop func() error, err error) {
	return nil, nil, errors.New("firecracker: microVMs need Linux and KVM")
}
