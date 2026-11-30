package firecracker

import (
	"fmt"
	"io"
)

// File types and modes in a cpio header, as in stat(2).
const (
	modeDir  = 0o040000
	modeFile = 0o100000
	modeChar = 0o020000
)

type cpioEntry struct {
	name         string
	mode         uint32
	rmaj, rmin   uint32 // a device node's major and minor
	data         []byte
	nlink, inode uint32
}

// writeInitrd writes the microVM's initrd, a cpio archive in the kernel's "newc" format: deskbox-guest as /init, a
// console for its output, and the dir it mounts the root image on. Owners are root and times are zero, so the same
// guest binary always gives the same archive.
func writeInitrd(w io.Writer, guest []byte) error {
	entries := []cpioEntry{
		{name: "dev", mode: modeDir | 0o755, nlink: 2},
		// The kernel opens /dev/console as init's stdin, stdout and stderr: the serial console, which is the log.
		{name: "dev/console", mode: modeChar | 0o600, rmaj: 5, rmin: 1, nlink: 1},
		{name: "newroot", mode: modeDir | 0o755, nlink: 2},
		{name: "init", mode: modeFile | 0o755, data: guest, nlink: 1},
		{name: "TRAILER!!!", nlink: 1},
	}
	for i, e := range entries {
		e.inode = uint32(i + 1)
		if e.name == "TRAILER!!!" {
			e.inode = 0
		}
		if err := writeEntry(w, e); err != nil {
			return err
		}
	}
	return nil
}

// writeEntry writes one newc header, the name and the data, each padded to 4 bytes.
func writeEntry(w io.Writer, e cpioEntry) error {
	name := e.name + "\x00"
	hdr := fmt.Sprintf("070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
		e.inode, e.mode, 0, 0, e.nlink, 0, len(e.data), 0, 0, e.rmaj, e.rmin, len(name), 0)
	if _, err := io.WriteString(w, hdr+name+pad(len(hdr)+len(name))); err != nil {
		return err
	}
	if _, err := w.Write(e.data); err != nil {
		return err
	}
	_, err := io.WriteString(w, pad(len(e.data)))
	return err
}

// pad is the NULs that bring n bytes to a multiple of 4.
func pad(n int) string { return "\x00\x00\x00"[:(4-n%4)%4] }
