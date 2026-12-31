//go:build darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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
	return filepath.Join(home, "Library", "Application Support", "kot")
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
		if _, err := exec.LookPath("sudo"); err == nil {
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
		SysProxySupported: true,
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

// IsKotPID verifies via `ps` that pid belongs to kot before terminating a stale PID.
func IsKotPID(pid int) bool {
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(string(out))))
	return base == "kot" || strings.HasPrefix(base, "kot-") || strings.Contains(base, "kcp-over-tcp")
}

func CleanupFirewallRules() {}

func parseNetworkSetupProxyState(out string) (enabled bool, server string, port string) {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch k {
		case "enabled":
			enabled = strings.EqualFold(v, "yes")
		case "server":
			server = v
		case "port":
			port = v
		}
	}
	return enabled, server, port
}

// CleanupLocalSystemProxy turns off macOS HTTP/HTTPS/SOCKS proxies on any network
// service whose active proxy still points to kot's local mixed listen address.
func CleanupLocalSystemProxy(expectedAddr string) {
	want := strings.TrimSpace(expectedAddr)
	if want == "" {
		return
	}
	wantHost, wantPort, err := net.SplitHostPort(want)
	if err != nil || wantPort == "" {
		return
	}
	if wantHost == "" || wantHost == "0.0.0.0" || wantHost == "::" {
		wantHost = "127.0.0.1"
	}
	out, err := exec.Command("networksetup", "-listallnetworkservices").Output()
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		svc := strings.TrimSpace(line)
		if svc == "" || strings.HasPrefix(svc, "An asterisk") || strings.HasPrefix(svc, "*") {
			continue
		}
		for _, pair := range [][2]string{
			{"-getwebproxy", "-setwebproxystate"},
			{"-getsecurewebproxy", "-setsecurewebproxystate"},
			{"-getsocksfirewallproxy", "-setsocksfirewallproxystate"},
		} {
			stOut, serr := exec.Command("networksetup", pair[0], svc).Output()
			if serr != nil {
				continue
			}
			en, srv, port := parseNetworkSetupProxyState(string(stOut))
			if en && strings.EqualFold(srv, wantHost) && port == wantPort {
				_ = exec.Command("networksetup", pair[1], svc, "off").Run()
			}
		}
	}
}

func RequestWindowsElevation(_ []string) (bool, bool, error) {
	return false, false, nil
}

func appleScriptQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// RequestDesktopElevation prompts macOS native TouchID / Administrator password
// via osascript and relaunches kotctl as root in the background while preserving
// the original user's -data-dir and -app-pid.
func RequestDesktopElevation(args []string) (launched bool, declined bool, err error) {
	exe, err := os.Executable()
	if err != nil {
		return false, false, err
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	var parts []string
	parts = append(parts, shellQuote(exe))
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	shCmd := "nohup " + strings.Join(parts, " ") + " >/dev/null 2>&1 </dev/null &"
	script := fmt.Sprintf("do shell script %s with administrator privileges", appleScriptQuote(shCmd))
	out, runErr := exec.Command("/usr/bin/osascript", "-e", script).CombinedOutput()
	if runErr != nil {
		msg := strings.TrimSpace(string(out))
		low := strings.ToLower(msg)
		if strings.Contains(low, "user canceled") || strings.Contains(low, "-128") {
			return false, true, errors.New("已取消 macOS 管理员授权")
		}
		if msg == "" {
			msg = runErr.Error()
		}
		return false, false, errors.New("macOS 管理员授权失败: " + msg)
	}
	return true, false, nil
}

// WatchParentProcessExit triggers onExit when the parent macOS GUI app exits
// (macOS has no Linux PR_SET_PDEATHSIG, so polling kill(pid, 0) prevents orphan daemons).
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
