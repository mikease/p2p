//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func elevateIfNeeded() (bool, error) {
	shell32 := syscall.NewLazyDLL("shell32.dll")
	isAdmin := shell32.NewProc("IsUserAnAdmin")
	admin, _, _ := isAdmin.Call()
	if admin != 0 {
		return false, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return false, err
	}
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(executable)
	arguments := make([]string, 0, len(os.Args)-1)
	for _, argument := range os.Args[1:] {
		arguments = append(arguments, syscall.EscapeArg(argument))
	}
	parameters, _ := syscall.UTF16PtrFromString(strings.Join(arguments, " "))
	directory, _ := syscall.UTF16PtrFromString(filepath.Dir(executable))
	result, _, callErr := shell32.NewProc("ShellExecuteW").Call(
		0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(parameters)), uintptr(unsafe.Pointer(directory)), 1,
	)
	if result <= 32 {
		if callErr != nil && !errors.Is(callErr, syscall.Errno(0)) {
			return false, callErr
		}
		return false, errors.New("Windows refused the administrator request")
	}
	return true, nil
}

func isAdministrator() bool {
	admin, _, _ := syscall.NewLazyDLL("shell32.dll").NewProc("IsUserAnAdmin").Call()
	return admin != 0
}

func networkServiceInstalled() bool {
	advapi32 := syscall.NewLazyDLL("advapi32.dll")
	openManager := advapi32.NewProc("OpenSCManagerW")
	closeHandle := advapi32.NewProc("CloseServiceHandle")
	manager, _, _ := openManager.Call(0, 0, 0x0001) // SC_MANAGER_CONNECT
	if manager == 0 {
		return false
	}
	defer closeHandle.Call(manager)
	name, err := syscall.UTF16PtrFromString("VirtualLANNetwork")
	if err != nil {
		return false
	}
	service, _, _ := advapi32.NewProc("OpenServiceW").Call(manager, uintptr(unsafe.Pointer(name)), 0x0004) // SERVICE_QUERY_STATUS
	if service == 0 {
		return false
	}
	closeHandle.Call(service)
	return true
}

func stopWhenParentExits(ctx context.Context, parentPID int, cancel context.CancelFunc) {
	go func() {
		handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(parentPID))
		if err != nil {
			cancel()
			return
		}
		defer windows.CloseHandle(handle)
		for {
			result, err := windows.WaitForSingleObject(handle, 1000)
			if err != nil || result == windows.WAIT_OBJECT_0 {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			default:
			}
		}
	}()
}

func configureChildProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

func openBrowser(target string) error {
	command := exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return command.Start()
}

type openFileNameW struct {
	structSize       uint32
	owner            uintptr
	instance         uintptr
	filter           *uint16
	customFilter     *uint16
	maxCustomFilter  uint32
	filterIndex      uint32
	file             *uint16
	maxFile          uint32
	fileTitle        *uint16
	maxFileTitle     uint32
	initialDirectory *uint16
	title            *uint16
	flags            uint32
	fileOffset       uint16
	fileExtension    uint16
	defaultExtension *uint16
	customData       uintptr
	hook             uintptr
	templateName     *uint16
	reserved         uintptr
	reservedSize     uint32
	flagsEx          uint32
}

func chooseSourceFile() (string, error) {
	return chooseFileWithDialog(false, "选择要发送的文件", "")
}

func chooseDestinationFile(suggested string) (string, error) {
	return chooseFileWithDialog(true, "选择文件保存位置", suggested)
}

func chooseFileWithDialog(save bool, title, suggested string) (string, error) {
	buffer := make([]uint16, 32768)
	if suggested != "" {
		encoded, err := syscall.UTF16FromString(filepath.Base(suggested))
		if err != nil || len(encoded) > len(buffer) {
			return "", errors.New("invalid suggested file name")
		}
		copy(buffer, encoded)
	}
	titlePointer, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return "", err
	}
	dialog := openFileNameW{
		file: &buffer[0], maxFile: uint32(len(buffer)), title: titlePointer,
		flags: 0x00080000 | 0x00000800 | 0x00000008,
	}
	if save {
		dialog.flags |= 0x00000002
	} else {
		dialog.flags |= 0x00001000
	}
	dialog.structSize = uint32(unsafe.Sizeof(dialog))
	commonDialog := syscall.NewLazyDLL("comdlg32.dll")
	procedure := commonDialog.NewProc("GetOpenFileNameW")
	if save {
		procedure = commonDialog.NewProc("GetSaveFileNameW")
	}
	result, _, _ := procedure.Call(uintptr(unsafe.Pointer(&dialog)))
	if result == 0 {
		code, _, _ := commonDialog.NewProc("CommDlgExtendedError").Call()
		if code == 0 {
			return "", nil
		}
		return "", fmt.Errorf("Windows file dialog failed: 0x%x", code)
	}
	return syscall.UTF16ToString(buffer), nil
}
