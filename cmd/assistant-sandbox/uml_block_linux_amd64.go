package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	"golang.org/x/sys/unix"
)

func umlSocketpair(label string) (*os.File, *os.File, error) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(pair[0]), label+"-host"), os.NewFile(uintptr(pair[1]), label+"-guest"), nil
}

func serveUMLBlock(socket *os.File, disk umlDiskDevice) (resultErr error) {
	image := disk.image
	if !disk.readOnly {
		defer func() { resultErr = errors.Join(resultErr, image.Flush()) }()
	}
	const (
		read = iota
		write
		flush
		zero
	)
	var header [16]byte
	var status [4]byte
	buffer := make([]byte, 1<<20)
	for {
		if _, err := io.ReadFull(socket, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		offset := int64(binary.LittleEndian.Uint64(header[:8])) //nolint:gosec // Negative offsets are rejected below.
		length := binary.LittleEndian.Uint32(header[8:12])
		operation := binary.LittleEndian.Uint32(header[12:])
		if offset < 0 || offset > image.Size() || int64(length) > image.Size()-offset ||
			uint64(length) > uint64(len(buffer)) || operation > zero ||
			(operation == flush && length != 0) || (operation != flush && length == 0) {
			return errors.New("invalid UML block request")
		}
		payload := buffer[:length]
		var err error
		switch operation {
		case read:
			_, err = image.ReadAt(payload, offset)
		case write:
			if _, err = io.ReadFull(socket, payload); err != nil {
				return err
			}
			if disk.readOnly {
				err = syscall.EROFS
			} else {
				_, err = image.WriteAt(payload, offset)
			}
		case flush:
			err = image.Flush()
		case zero:
			if disk.readOnly {
				err = syscall.EROFS
			} else {
				clear(payload)
				_, err = image.WriteAt(payload, offset)
			}
		}
		var result syscall.Errno
		switch {
		case errors.Is(err, errno.NoSpace), errors.Is(err, syscall.ENOSPC):
			result = syscall.ENOSPC
		case errors.Is(err, syscall.EROFS):
			result = syscall.EROFS
		case err != nil:
			result = syscall.EIO
		}
		binary.LittleEndian.PutUint32(status[:], uint32(result))
		if _, err := socket.Write(status[:]); err != nil {
			return err
		}
		if operation == read && result == 0 {
			if _, err := socket.Write(payload); err != nil {
				return err
			}
		}
		if result == syscall.EIO {
			return fmt.Errorf("UML block device: %w", err)
		}
	}
}
