//go:build !windows && !darwin

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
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

var (
	rootAvailOnce   sync.Once
	rootAvailCached bool
)

func probeRootAvailable() bool {
	rootAvailOnce.Do(func() {
		if os.Geteuid() == 0 {
			rootAvailCached = true
			return
		}
		for _, p := range []string{"/system/bin/su", "/system/xbin/su", "/sbin/su", "/su/bin/su"} {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				rootAvailCached = true
				return
			}
		}
		if _, err := exec.LookPath("su"); err == nil {
			rootAvailCached = true
		}
	})
	return rootAvailCached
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

func IsKotPID(_ int) bool { return true }

func CleanupFirewallRules() {}

func CleanupLocalSystemProxy(_ string) {}

func RequestWindowsElevation(_ []string) (bool, bool, error) {
	return false, false, nil
}

func RequestDesktopElevation(_ []string) (bool, bool, error) {
	return false, false, errors.New("当前系统请使用 sudo 启动以获取 root 权限")
}

func WaitForProcessExit(pid int, timeout time.Duration) {
	if pid <= 1 {
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func MatchParentDirOwnership(path string) {
	if os.Geteuid() != 0 {
		return
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return
	}
	st, ok := dirInfo.Sys().(*syscall.Stat_t)
	if !ok || st == nil || st.Uid == 0 {
		return
	}
	_ = os.Lchown(path, int(st.Uid), int(st.Gid))
}

func WatchParentProcessExit(ctx context.Context, appPID int, onExit func()) {
	if appPID <= 1 || onExit == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := syscall.Kill(appPID, 0); err != nil && err == syscall.ESRCH {
					onExit()
					return
				}
			}
		}
	}()
}
