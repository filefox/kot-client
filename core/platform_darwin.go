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
	s = strings.ReplaceAll(s, "\r", `\r`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return `"` + s + `"`
}

// RequestDesktopElevation prompts macOS native TouchID / Administrator password
// via osascript and launches kotctl as a root launchd service (RunAtLoad=false,
// KeepAlive=false) so macOS does not reap the daemon when the temporary
// authorization shell exits.
func RequestDesktopElevation(args []string) (launched bool, declined bool, err error) {
	exe, err := os.Executable()
	if err != nil {
		return false, false, err
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}

	stagedKotctl := filepath.Join(darwinElevatedBinDir, "kotctl")
	stagedKot := filepath.Join(darwinElevatedBinDir, "kot")
	daemonArgs, dataDir, origKotBin := prepareDarwinElevateArgs(args, stagedKotctl, stagedKot)
	if origKotBin != "" {
		if resolved, rerr := filepath.EvalSymlinks(origKotBin); rerr == nil {
			origKotBin = resolved
		}
		if fi, serr := os.Stat(origKotBin); serr != nil || fi.IsDir() {
			origKotBin = ""
			daemonArgs, dataDir, _ = prepareDarwinElevateArgs(args, stagedKotctl, "")
		}
	}

	logPath := "/tmp/kot-elevated-kotctl.log"
	if strings.TrimSpace(dataDir) != "" {
		logPath = filepath.Join(dataDir, "elevated-kotctl.log")
	}
	plistContent := buildDarwinLaunchDaemonPlist(darwinLaunchDaemonLabel, daemonArgs, logPath)
	tmpFile, err := os.CreateTemp("", "kot-launchd-*.plist")
	if err != nil {
		return false, false, fmt.Errorf("创建临时 plist 失败: %w", err)
	}
	tmpPlist := tmpFile.Name()
	defer os.Remove(tmpPlist)
	if _, err := tmpFile.WriteString(plistContent); err != nil {
		_ = tmpFile.Close()
		return false, false, fmt.Errorf("写入临时 plist 失败: %w", err)
	}
	_ = tmpFile.Close()
	_ = os.Chmod(tmpPlist, 0o644)

	shCmd := buildDarwinElevateShellScript(exe, origKotBin, tmpPlist, logPath)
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

// WaitForProcessExit waits up to timeout for pid to terminate so an elevated
// kotctl does not race with the exiting unprivileged kotctl on ports or kot.pid.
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

// MatchParentDirOwnership ensures files written by root kotctl inside a user-owned
// data directory retain the user's uid/gid so later unprivileged launches can still read/write them.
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
				if err := syscall.Kill(appPID, 0); errors.Is(err, syscall.ESRCH) {
					onExit()
					return
				}
			}
		}
	}()
}
