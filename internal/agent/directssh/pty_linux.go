//go:build linux

package directssh

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// OpenPTY 在 Linux 上以纯 Go 零 CGO 方式通过 /dev/ptmx + TIOCGPTN/TIOCSPTLCK 分配 PTY。
func OpenPTY() (*PTY, error) {
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	master := os.NewFile(uintptr(masterFD), "/dev/ptmx")

	ptsNum, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("ioctl TIOCGPTN: %w", err)
	}

	var unlock int32 = 0
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(masterFD), unix.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		_ = master.Close()
		return nil, fmt.Errorf("ioctl TIOCSPTLCK: %w", errno)
	}

	slavePath := fmt.Sprintf("/dev/pts/%d", ptsNum)
	slaveFD, err := unix.Open(slavePath, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("open %s: %w", slavePath, err)
	}
	slave := os.NewFile(uintptr(slaveFD), slavePath)

	return &PTY{
		Master:    master,
		Slave:     slave,
		SlavePath: slavePath,
	}, nil
}
