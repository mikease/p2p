//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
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

func configureChildProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

func openBrowser(target string) error {
	command := exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return command.Start()
}
