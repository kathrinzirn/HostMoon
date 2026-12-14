//go:build darwin

package directssh

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// OpenPTY 在 macOS (Darwin) 上以纯 Go 零 CGO 方式通过 /dev/ptmx + TIOCPTYGRANT/TIOCPTYUNLK/TIOCPTYGNAME 分配 PTY。
func OpenPTY() (*PTY, error) {
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	master := os.NewFile(uintptr(masterFD), "/dev/ptmx")

	if errno := unix.IoctlSetInt(masterFD, unix.TIOCPTYGRANT, 0); errno != nil {
		_ = master.Close()
		return nil, fmt.Errorf("ioctl TIOCPTYGRANT: %w", errno)
	}
	if errno := unix.IoctlSetInt(masterFD, unix.TIOCPTYUNLK, 0); errno != nil {
		_ = master.Close()
		return nil, fmt.Errorf("ioctl TIOCPTYUNLK: %w", errno)
	}

	var nameBuf [128]byte
	// Darwin 的 TIOCPTYGNAME 接受固定 128 字节的输出缓冲。传给 libSystem 的
	// 第三个参数是机器字，须将地址固定到调用结束。
	var pin runtime.Pinner
	pin.Pin(&nameBuf[0])
	errno := unix.IoctlSetInt(masterFD, unix.TIOCPTYGNAME, int(uintptr(unsafe.Pointer(&nameBuf[0]))))
	pin.Unpin()
	if errno != nil {
		_ = master.Close()
		return nil, fmt.Errorf("ioctl TIOCPTYGNAME: %w", errno)
	}
	if idx := bytes.IndexByte(nameBuf[:], 0); idx >= 0 {
		slavePath := string(nameBuf[:idx])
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
	_ = master.Close()
	return nil, fmt.Errorf("ioctl TIOCPTYGNAME returned unterminated path")
}
