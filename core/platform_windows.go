//go:build windows

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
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

func RequestDesktopElevation(args []string) (bool, bool, error) {
	return RequestWindowsElevation(args)
}

// WaitForProcessExit waits up to timeout for pid to exit before binding ports.
func WaitForProcessExit(pid int, timeout time.Duration) {
	if pid <= 0 {
		return
	}
	hProc, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(hProc)
	ms := uint32(timeout.Milliseconds())
	if ms == 0 {
		ms = 5000
	}
	_, _ = windows.WaitForSingleObject(hProc, ms)
}

func MatchParentDirOwnership(_ string) {}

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

var (
	detectEnvMu     sync.Mutex
	detectEnvCached EnvInfo
	detectEnvAt     time.Time
)

func DetectEnv() EnvInfo {
	detectEnvMu.Lock()
	if !detectEnvAt.IsZero() && time.Since(detectEnvAt) < 30*time.Second {
		v := detectEnvCached
		detectEnvMu.Unlock()
		return v
	}
	detectEnvMu.Unlock()

	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	npcap := filepath.Join(sysRoot, "System32", "Npcap", "wpcap.dll")
	_, err := os.Stat(npcap)
	admin := IsPrivileged()
	env := EnvInfo{
		OS:                "windows",
		IsAdmin:           admin,
		RootAvailable:     admin,
		NpcapSupported:    true,
		NpcapInstalled:    err == nil,
		WinDivertFound:    findWinDivert(),
		FirewallServiceOK: isServiceRunning("mpssvc"),
		SysProxySupported: true,
	}
	detectEnvMu.Lock()
	detectEnvCached = env
	detectEnvAt = time.Now()
	detectEnvMu.Unlock()
	return env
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

var (
	modWininet             = windows.NewLazySystemDLL("wininet.dll")
	procInternetSetOptionW = modWininet.NewProc("InternetSetOptionW")
)

const (
	winInternetSettingsPath          = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	winInternetOptionRefresh         = 37
	winInternetOptionSettingsChanged = 39
)

// CleanupLocalSystemProxy disables Windows ProxyEnable when it still points to
// kot's local proxy address (e.g. after hard-killing kot.exe on Stop).
func CleanupLocalSystemProxy(expectedAddr string) {
	want := strings.TrimSpace(expectedAddr)
	if want == "" {
		return
	}
	if host, port, err := net.SplitHostPort(want); err == nil {
		if host == "" || host == "0.0.0.0" || host == "::" {
			want = net.JoinHostPort("127.0.0.1", port)
		}
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, winInternetSettingsPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	en, _, errEn := k.GetIntegerValue("ProxyEnable")
	srv, _, errSrv := k.GetStringValue("ProxyServer")
	if errEn != nil || en == 0 || errSrv != nil {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(srv), want) {
		return
	}
	if err := k.SetDWordValue("ProxyEnable", 0); err == nil {
		_, _, _ = procInternetSetOptionW.Call(0, winInternetOptionSettingsChanged, 0, 0)
		_, _, _ = procInternetSetOptionW.Call(0, winInternetOptionRefresh, 0, 0)
	}
}

func buildFirewallCleanupNetshBatch() string {
	var b strings.Builder
	for _, name := range []string{"kot-in", "kot-out", "kcp-over-tcp-in", "kcp-over-tcp-out"} {
		b.WriteString("advfirewall firewall delete rule name=")
		b.WriteString(name)
		b.WriteByte('\n')
	}
	b.WriteString("bye\n")
	return b.String()
}

// CleanupFirewallRules removes both kot* and legacy kcp-over-tcp* firewall rules on hard stop
// using a single fast netsh stdin batch (~80-150ms vs 5-12s for PowerShell NetSecurity).
func CleanupFirewallRules() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "netsh")
	HideCmdWindow(cmd)
	cmd.Stdin = strings.NewReader(buildFirewallCleanupNetshBatch())
	_ = cmd.Run()
}
