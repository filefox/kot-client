//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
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
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/tmp/kot-client"
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "kot")
	}
	return filepath.Join(home, ".config", "kot")
}

func HideCmdWindow(_ *exec.Cmd) {}

func IsPrivileged() bool {
	return os.Geteuid() == 0
}

func probeRootAvailable() bool {
	if os.Geteuid() == 0 {
		return true
	}
	for _, p := range []string{"/system/bin/su", "/system/xbin/su", "/sbin/su", "/su/bin/su"} {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return true
		}
	}
	if _, err := exec.LookPath("su"); err == nil {
		return true
	}
	return false
}

func DetectEnv() EnvInfo {
	return EnvInfo{
		OS:                runtime.GOOS,
		IsAdmin:           IsPrivileged(),
		RootAvailable:     probeRootAvailable(),
		FirewallServiceOK: true,
		SysProxySupported: runtime.GOOS == "darwin" || runtime.GOOS == "linux",
	}
}

func SignalTerminate(p *os.Process) bool {
	if p == nil {
		return false
	}
	return p.Signal(syscall.SIGTERM) == nil
}

func SignalReload(p *os.Process) bool {
	if p == nil {
		return false
	}
	return p.Signal(syscall.SIGHUP) == nil
}

func CleanupFirewallRules() {}
