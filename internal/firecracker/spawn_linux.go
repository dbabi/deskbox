package firecracker

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
)

// spawn starts the VMM as uid (and its gid) with /dev/kvm's group, inside the cgroup dir from its first instruction,
// in a network namespace of its own: Firecracker needs no network to serve a VM that has none. It dies with deskboxd.
// wait reaps it; stop kills it.
func spawn(bin string, args []string, uid uint32, cgroup string, log io.Writer) (wait, stop func() error, err error) {
	kvm, err := os.Stat("/dev/kvm")
	if err != nil {
		return nil, nil, err
	}
	st, ok := kvm.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, nil, fmt.Errorf("/dev/kvm: no owner")
	}
	cg, err := os.Open(cgroup)
	if err != nil {
		return nil, nil, err
	}
	defer cg.Close()
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential:  &syscall.Credential{Uid: uid, Gid: uid, Groups: []uint32{st.Gid}},
		Cloneflags:  syscall.CLONE_NEWNET,
		UseCgroupFD: true,
		CgroupFD:    int(cg.Fd()),
		Pdeathsig:   syscall.SIGKILL,
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return cmd.Wait, cmd.Process.Kill, nil
}
