//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskFlagNoUI       = 0x00000400
	swHide                = 0
)

type shellExecuteInfoW struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIconOrMon   uintptr
	hProcess     windows.Handle
}

var (
	modShell32          = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteExW = modShell32.NewProc("ShellExecuteExW")
)

func buildElevatedWindowsParams(args []string) string {
	filtered := make([]string, 0, len(args)+1)
	for _, a := range args {
		low := strings.ToLower(strings.TrimSpace(a))
		if low == "-no-elevate" || low == "--no-elevate" ||
			strings.HasPrefix(low, "-no-elevate=") || strings.HasPrefix(low, "--no-elevate=") {
			continue
		}
		filtered = append(filtered, syscall.EscapeArg(a))
	}
	filtered = append(filtered, "-no-elevate")
	return strings.Join(filtered, " ")
}

// RequestWindowsElevation relaunches kotctl.exe via ShellExecuteExW("runas")
// so Windows prompts UAC once at startup. If the user clicks No, Windows returns
// ERROR_CANCELLED without an extra error dialog and the caller degrades to UDP.
func RequestWindowsElevation(args []string) (launched bool, declined bool, err error) {
	exe, err := os.Executable()
	if err != nil {
		return false, false, err
	}
	verbPtr, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return false, false, err
	}
	filePtr, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return false, false, err
	}
	paramsPtr, err := windows.UTF16PtrFromString(buildElevatedWindowsParams(args))
	if err != nil {
		return false, false, err
	}
	dirPtr, err := windows.UTF16PtrFromString(filepath.Dir(exe))
	if err != nil {
		return false, false, err
	}

	sei := shellExecuteInfoW{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		fMask:        seeMaskNoCloseProcess | seeMaskFlagNoUI,
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: paramsPtr,
		lpDirectory:  dirPtr,
		nShow:        swHide,
	}
	r1, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r1 != 0 {
		if sei.hProcess != 0 {
			_ = windows.CloseHandle(sei.hProcess)
		}
		return true, false, nil
	}
	if errors.Is(callErr, windows.ERROR_CANCELLED) {
		return false, true, nil
	}
	return false, false, callErr
}

// WatchParentProcessExit monitors the desktop GUI parent PID (passed via -app-pid)
// so an elevated kotctl.exe shuts down gracefully when the unelevated GUI exits.
func WatchParentProcessExit(ctx context.Context, pid int, onExit func()) {
	if pid <= 0 || onExit == nil {
		return
	}
	hProc, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			onExit()
		}
		return
	}
	go func() {
		defer windows.CloseHandle(hProc)
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			ev, werr := windows.WaitForSingleObject(hProc, 500)
			if werr != nil || ev == windows.WAIT_OBJECT_0 {
				onExit()
				return
			}
		}
	}()
}

type EnvInfo struct {
	OS                string `json:"os"`
	IsAdmin           bool   `json:"is_admin"`
	RootAvailable     bool   `json:"root_available"`
	NpcapSupported    bool   `json:"npcap_supported"`
	NpcapInstalled    bool   `json:"npcap_installed"`
	WinDivertFound    bool   `json:"windivert_found"`
	FirewallServiceOK bool   `json:"firewall_service_ok"`
	SysProxySupported bool   `json:"sysproxy_supported"`
}

func DefaultDataDir() string {
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "kot")
}

func HideCmdWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

func IsPrivileged() bool {
	var sid *windows.SID
	err := windows.AllocateAndInitializeSid(
		&windows.SECURITY_NT_AUTHORITY, 2,
		windows.SECURITY_BUILTIN_DOMAIN_RID,
		windows.DOMAIN_ALIAS_RID_ADMINS,
		0, 0, 0, 0, 0, 0, &sid,
	)
	if err != nil {
		return false
	}
	defer windows.FreeSid(sid)
	m, err := windows.Token(0).IsMember(sid)
	return err == nil && m
}

func isServiceRunning(name string) bool {
	cmd := exec.Command("sc", "query", name)
	HideCmdWindow(cmd)
	out, err := cmd.Output()
	return err == nil && strings.Contains(strings.ToUpper(string(out)), "RUNNING")
}

func findWinDivert() bool {
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		for _, cand := range []string{
			filepath.Join(d, "WinDivert.dll"),
			filepath.Join(d, "bin", "WinDivert.dll"),
			filepath.Join(DefaultDataDir(), "WinDivert.dll"),
		} {
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				return true
			}
		}
	}
	return false
}

func DetectEnv() EnvInfo {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	npcap := filepath.Join(sysRoot, "System32", "Npcap", "wpcap.dll")
	_, err := os.Stat(npcap)
	admin := IsPrivileged()
	return EnvInfo{
		OS:                "windows",
		IsAdmin:           admin,
		RootAvailable:     admin,
		NpcapSupported:    true,
		NpcapInstalled:    err == nil,
		WinDivertFound:    findWinDivert(),
		FirewallServiceOK: isServiceRunning("mpssvc"),
		SysProxySupported: true,
	}
}

func SignalTerminate(_ *os.Process) bool { return false }
func SignalReload(_ *os.Process) bool    { return false }

// IsKotPID verifies that pid currently belongs to kot.exe before terminating a stale PID.
func IsKotPID(pid int) bool {
	if pid <= 0 {
		return false
	}
	cmd := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH")
	HideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	low := strings.ToLower(string(out))
	return strings.Contains(low, `"kot.exe"`) || strings.Contains(low, `"kcp-over-tcp.exe"`)
}

// CleanupFirewallRules removes both kot* and legacy kcp-over-tcp* firewall rules on hard stop.
func CleanupFirewallRules() {
	ps := exec.Command(
		"powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command",
		`Get-NetFirewallRule -DisplayName 'kot*','kcp-over-tcp*' -ErrorAction SilentlyContinue | Remove-NetFirewallRule -ErrorAction SilentlyContinue`,
	)
	HideCmdWindow(ps)
	if err := ps.Run(); err == nil {
		return
	}
	for _, name := range []string{"kot-in", "kot-out", "kcp-over-tcp-in", "kcp-over-tcp-out"} {
		cmd := exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name="+name)
		HideCmdWindow(cmd)
		_ = cmd.Run()
	}
}
