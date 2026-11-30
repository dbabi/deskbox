package firecracker

import (
	"errors"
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
	gid, err := kvmGroup(kvm)
	if err != nil {
		return nil, nil, err
	}
	cg, err := os.Open(cgroup)
	if err != nil {
		return nil, nil, err
	}
	defer cg.Close()
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential:  &syscall.Credential{Uid: uid, Gid: uid, Groups: []uint32{gid}},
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

// kvmGroup is the group the VMM opens /dev/kvm through, as a supplementary group. Never root's: with it the VMM, the
// sandbox's host-side process, could read whatever group root may read. And one that may open the device read-write.
func kvmGroup(kvm os.FileInfo) (uint32, error) {
	st, ok := kvm.Sys().(*syscall.Stat_t)
	switch {
	case !ok:
		return 0, errors.New("/dev/kvm: no owner")
	case st.Gid == 0:
		return 0, errors.New("/dev/kvm belongs to group root: give it a group of its own, such as kvm (a udev rule), " +
			"so the VMM need not run with gid 0")
	case kvm.Mode().Perm()&0o060 != 0o060:
		return 0, fmt.Errorf("/dev/kvm is mode %o: its group %d can't open it read-write", kvm.Mode().Perm(), st.Gid)
	}
	return st.Gid, nil
}
