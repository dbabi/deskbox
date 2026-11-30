package session

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// Runtime starts and stops sandboxes from OCI bundles.
type Runtime interface {
	Name() string
	// Start creates and starts sandbox id from bundle; the sandbox's stdout and stderr go to log.
	Start(ctx context.Context, id, bundle string, log io.Writer) error
	// Kill stops sandbox id and removes its state. It succeeds if the sandbox is already gone.
	Kill(id string) error
	// Exec runs argv in sandbox id as the session user and returns its combined output.
	Exec(ctx context.Context, id string, argv []string) ([]byte, error)
}

// SocketNamer is a Runtime whose guest reaches deskboxd's ctl and egress sockets under names of its own, in the
// sandbox's sock dir. Without it they are ctl.sock and egress.sock, which OCI runtimes bind-mount into the sandbox.
// Firecracker connects a guest's vsock connections to <uds_path>_<port> instead.
type SocketNamer interface {
	SocketNames() (ctl, egress string)
}

// Snapshotter is a Runtime that can start sandboxes from a snapshot of one it booted (Config.Snapshot). A sandbox
// started from the snapshot still has its own bundle, and so its own uid, limits, sockets and CA; its guest dials its
// ctl socket again and says hello again.
type Snapshotter interface {
	// StartTemplate is Start, but always boots in full, with the guest ready to be snapshotted: the template of the
	// next snapshot, booted while Start still restores from the current one.
	StartTemplate(ctx context.Context, id, bundle string, log io.Writer) error
	// Snapshot saves sandbox id, which StartTemplate booted and whose guest has said hello. From then on every Start
	// restores from it, in place of the snapshot before, whose clones keep running. id itself is not resumed: the
	// session manager destroys it.
	Snapshot(ctx context.Context, id string) error
}

// OCI drives an OCI runtime CLI: runc, crun, or runsc (gVisor) with its global flags in Flags.
type OCI struct {
	Bin   string
	Root  string   // --root state dir
	Flags []string // extra global flags, e.g. runsc's --network=none
	// ExecFlags go to exec; runc and crun need --no-new-privs there, exec doesn't take it from the spec.
	ExecFlags []string
}

func (o OCI) Name() string { return o.Bin }

func (o OCI) cmd(ctx context.Context, args ...string) *exec.Cmd {
	a := append([]string{"--root", o.Root}, o.Flags...)
	return exec.CommandContext(ctx, o.Bin, append(a, args...)...)
}

func (o OCI) run(ctx context.Context, args ...string) error {
	var out bytes.Buffer
	c := o.cmd(ctx, args...)
	c.Stdout, c.Stderr = &out, &out
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s %s: %v: %s", o.Bin, args[0], err, strings.TrimSpace(out.String()))
	}
	return nil
}

// Start runs create then start, so a failed create never leaves a half-started sandbox.
func (o OCI) Start(ctx context.Context, id, bundle string, log io.Writer) error {
	c := o.cmd(ctx, "create", "--bundle", bundle, id)
	c.Stdout, c.Stderr = log, log
	if err := c.Run(); err != nil {
		o.Kill(id)
		return fmt.Errorf("%s create: %v", o.Bin, err)
	}
	if err := o.run(ctx, "start", id); err != nil {
		o.Kill(id)
		return err
	}
	return nil
}

func (o OCI) Kill(id string) error {
	ctx := context.Background()
	o.run(ctx, "kill", id, "KILL") // already stopped is fine; delete --force reports real failures
	err := o.run(ctx, "delete", "--force", id)
	if err != nil && (strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "not found")) {
		return nil
	}
	return err
}

func (o OCI) Exec(ctx context.Context, id string, argv []string) ([]byte, error) {
	args := append(append([]string{"exec", "--user", "1000:1000"}, o.ExecFlags...), id)
	c := o.cmd(ctx, append(args, argv...)...)
	return c.CombinedOutput()
}
