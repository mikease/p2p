//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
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

const virtualLANFirewallRule = "Virtual LAN Encrypted Network"

var runFirewallPowerShell = runEncodedPowerShell
var runUpdateSignaturePowerShell = runUpdateSignatureCheck
var startUpdateInstaller = func(path string) error { return exec.Command(path).Start() }

func platformFirewall(ctx context.Context, program string, repair bool) (FirewallReport, error) {
	absolute, err := filepath.Abs(program)
	if err != nil {
		return FirewallReport{}, err
	}
	info, err := os.Stat(absolute)
	if err != nil || info.IsDir() || !strings.EqualFold(filepath.Base(absolute), "client.exe") {
		return FirewallReport{}, errors.New("firewall target must be the existing client.exe")
	}
	script := firewallCheckScript
	if repair {
		script = firewallRepairScript + "\n" + firewallCheckScript
	}
	output, err := runFirewallPowerShell(ctx, script, absolute)
	if err != nil {
		return FirewallReport{}, err
	}
	var report FirewallReport
	if err := json.Unmarshal(output, &report); err != nil {
		return FirewallReport{}, fmt.Errorf("decode firewall report: %w", err)
	}
	report.Program = absolute
	report.RuleName = virtualLANFirewallRule
	report.NeedsRepair = report.FirewallEnabled && !report.RulePresent
	return report, nil
}

const firewallRepairScript = `$ErrorActionPreference = 'Stop'
$name = 'Virtual LAN Encrypted Network'
$program = [IO.Path]::GetFullPath($env:VIRTUAL_LAN_FIREWALL_PROGRAM)
Get-NetFirewallRule -DisplayName $name -ErrorAction SilentlyContinue | Remove-NetFirewallRule
New-NetFirewallRule -DisplayName $name -Group 'Virtual LAN' -Direction Inbound -Action Allow -Enabled True -Profile Any -Program $program -Protocol UDP -EdgeTraversalPolicy Allow | Out-Null`

const firewallCheckScript = `$ErrorActionPreference = 'Stop'
$name = 'Virtual LAN Encrypted Network'
$program = [IO.Path]::GetFullPath($env:VIRTUAL_LAN_FIREWALL_PROGRAM)
$enabled = @((Get-NetFirewallProfile -ErrorAction Stop) | Where-Object Enabled).Count -gt 0
$present = $false
foreach ($rule in @(Get-NetFirewallRule -DisplayName $name -ErrorAction SilentlyContinue)) {
  $app = $rule | Get-NetFirewallApplicationFilter
  $port = $rule | Get-NetFirewallPortFilter
  $ruleProgram = ''
  if ($app -and $app.Program -and $app.Program -ne 'Any') {
    try { $ruleProgram = [IO.Path]::GetFullPath($app.Program) } catch { $ruleProgram = '' }
  }
  if ($rule.Enabled -eq 'True' -and $rule.Direction -eq 'Inbound' -and $rule.Action -eq 'Allow' -and
      $ruleProgram -eq $program -and $port -and $port.Protocol -eq 'UDP') { $present = $true }
}
[pscustomobject]@{supported=$true; firewall_enabled=$enabled; rule_present=$present; needs_repair=($enabled -and -not $present)} | ConvertTo-Json -Compress`

func runEncodedPowerShell(ctx context.Context, script, program string) ([]byte, error) {
	encoded := base64.StdEncoding.EncodeToString([]byte(stringsToUTF16LE(script)))
	command := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", encoded)
	command.Env = append(os.Environ(), "VIRTUAL_LAN_FIREWALL_PROGRAM="+program)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := command.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("Windows firewall command failed: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, err
	}
	return output, nil
}

func stringsToUTF16LE(value string) string {
	encoded, _ := syscall.UTF16FromString(value)
	if len(encoded) > 0 {
		encoded = encoded[:len(encoded)-1]
	}
	bytes := make([]byte, len(encoded)*2)
	for index, unit := range encoded {
		bytes[index*2] = byte(unit)
		bytes[index*2+1] = byte(unit >> 8)
	}
	return string(bytes)
}

func verifyUpdateInstaller(ctx context.Context, installerPath string) error {
	absolute, err := filepath.Abs(installerPath)
	if err != nil {
		return err
	}
	info, err := os.Stat(absolute)
	if err != nil || info.IsDir() || !strings.EqualFold(filepath.Ext(absolute), ".exe") {
		return errors.New("update installer is not an existing executable")
	}
	output, err := runUpdateSignaturePowerShell(ctx, absolute)
	if err != nil {
		return err
	}
	var result struct {
		Status  string `json:"status"`
		Subject string `json:"subject"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return fmt.Errorf("decode Authenticode report: %w", err)
	}
	if !strings.EqualFold(result.Status, "Valid") || strings.TrimSpace(result.Subject) == "" {
		return fmt.Errorf("Authenticode status is %s", result.Status)
	}
	return nil
}

func runUpdateSignatureCheck(ctx context.Context, installerPath string) ([]byte, error) {
	script := `$ErrorActionPreference = 'Stop'
$signature = Get-AuthenticodeSignature -LiteralPath $env:VIRTUAL_LAN_UPDATE_PATH
[pscustomobject]@{status=$signature.Status.ToString(); subject=if ($signature.SignerCertificate) {$signature.SignerCertificate.Subject} else {''}} | ConvertTo-Json -Compress`
	encoded := base64.StdEncoding.EncodeToString([]byte(stringsToUTF16LE(script)))
	command := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", encoded)
	command.Env = append(os.Environ(), "VIRTUAL_LAN_UPDATE_PATH="+installerPath)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("inspect installer signature: %w", err)
	}
	return output, nil
}

func launchUpdateInstaller(installerPath string) error {
	absolute, err := filepath.Abs(installerPath)
	if err != nil {
		return err
	}
	if err := verifyUpdateInstaller(context.Background(), absolute); err != nil {
		return err
	}
	return startUpdateInstaller(absolute)
}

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
