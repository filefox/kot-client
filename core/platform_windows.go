//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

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
