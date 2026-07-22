//go:build windows

package filetransfer

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

func replaceCompletedFile(source, destination string, allowOverwrite bool) error {
	if !allowOverwrite {
		if _, err := os.Stat(destination); err == nil {
			return errors.New("destination already exists")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	sourcePointer, err := syscall.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	destinationPointer, err := syscall.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	flags := uintptr(0x00000008) // MOVEFILE_WRITE_THROUGH
	if allowOverwrite {
		flags |= 0x00000001 // MOVEFILE_REPLACE_EXISTING
	}
	result, _, callErr := syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW").Call(
		uintptr(unsafe.Pointer(sourcePointer)), uintptr(unsafe.Pointer(destinationPointer)), flags,
	)
	if result == 0 {
		if callErr != nil && !errors.Is(callErr, syscall.Errno(0)) {
			return callErr
		}
		return errors.New("unable to install completed file")
	}
	return nil
}
