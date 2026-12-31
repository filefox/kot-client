package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	StateStopped  = "stopped"
	StateStarting = "starting"
	StateRunning  = "running"
	StateError    = "error"
)

var (
	semverRe         = regexp.MustCompile(`v(\d+)\.(\d+)\.(\d+)`)
	semverFullRe     = regexp.MustCompile(`v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?`)
	fakeTCPUnavailRe = regexp.MustCompile(`Fake-TCP unavailable \(([^)]+)\)`)
)

type CoreStatus struct {
	State              string `json:"state"`
	Error              string `json:"error,omitempty"`
	PID                int    `json:"pid,omitempty"`
	BinaryPath         string `json:"binary_path"`
	Found              bool   `json:"found"`
	IsLegacyCore       bool   `json:"is_legacy_core"`
	RunningAsRoot      bool   `json:"running_as_root"`
	Version            string `json:"version,omitempty"`
	VersionTag         string `json:"version_tag,omitempty"`
	RecommendedVersion string `json:"recommended_version"`
	UpdateRecommended  bool   `json:"update_recommended"`
}

// KotStatusSnapshot mirrors kot v3.0.0's /status.json endpoint payload.
type KotStatusSnapshot struct {
	TxPackets     uint64                `json:"tx_packets"`
	RxPackets     uint64                `json:"rx_packets"`
	TxBytes       uint64                `json:"tx_bytes"`
	RxBytes       uint64                `json:"rx_bytes"`
	AuthDrops     uint64                `json:"auth_drops"`
	RxQueueDrops  uint64                `json:"rx_queue_drops"`
	ActiveStreams int64                 `json:"active_streams"`
	Reconnects    uint64                `json:"reconnects"`
	Endpoints     []KotEndpointStatus   `json:"endpoints"`
	Routing       *KotRoutingSnapshot   `json:"routing,omitempty"`
}

type KotEndpointStatus struct {
	Name           string  `json:"name"`
	ServerAddr     string  `json:"server_addr"`
	Transport      string  `json:"transport,omitempty"`
	TransportTier  int     `json:"transport_tier,omitempty"`
	ActivePort     uint16  `json:"active_port,omitempty"`
	ActivePipes    int     `json:"active_pipes"`
	HealthySlots   int     `json:"healthy_slots"`
	SRTTMs         int32   `json:"srtt_ms"`
	LossPct        float64 `json:"loss_pct"`
	TargetMbps     float64 `json:"target_mbps"`
	EffectiveMbps  float64 `json:"effective_mbps"`
	WireMbps       float64 `json:"wire_mbps"`
	ActiveFECPct   int     `json:"active_fec_pct"`
	ParityShards   int     `json:"parity_shards"`
	AdaptiveMTU    int     `json:"adaptive_mtu,omitempty"`
	NativeDatagram bool    `json:"native_datagram,omitempty"`
	Reinject       bool    `json:"reinject"`
	ElasticStripe  bool    `json:"elastic_stripe"`
}

type KotRoutingSnapshot struct {
	Mode           string             `json:"mode"`
	Balancer       string             `json:"balancer"`
	Selected       string             `json:"selected,omitempty"`
	Scores         []KotEndpointScore `json:"scores,omitempty"`
	DirectCount    uint64             `json:"direct_count"`
	ProxyCount     uint64             `json:"proxy_count"`
	BlockCount     uint64             `json:"block_count"`
	TUNActive      bool               `json:"tun_active"`
	TProxyActive   bool               `json:"tproxy_active"`
	SysProxyActive bool               `json:"sysproxy_active"`
}

type KotEndpointScore struct {
	Name    string  `json:"name"`
	Score   float64 `json:"score"`
	Healthy bool    `json:"healthy"`
	SRTTMs  int32   `json:"srtt_ms"`
	LossPct float64 `json:"loss_pct"`
}

type Supervisor struct {
	dataDir string
	logs    *LogBuffer
	httpCli *http.Client

	mu         sync.RWMutex
	opMu       sync.Mutex
	state      string
	lastErr    string
	cmd            *exec.Cmd
	doneCh         chan struct{}
	pid            int
	binPath        string
	isLegacy       bool
	asRoot         bool
	version        string
	versionTag     string
	desiredRunning       bool
	crashCount           int
	lastSettings         AppSettings
	startedAt            time.Time
	actualMixedListen    string
	actualDNSListen      string
	actualProviderListen string
	onRawPrivCached      func(avail bool, reason string)

	verCacheMu sync.Mutex
	verPath    string
	verMtime   int64
	verSize    int64
	bundledBin string
}

func NewSupervisor(dataDir string, logs *LogBuffer) *Supervisor {
	return &Supervisor{
		dataDir: dataDir,
		logs:    logs,
		state:   StateStopped,
		httpCli: &http.Client{Timeout: 1200 * time.Millisecond},
	}
}

func (s *Supervisor) SetBundledBinary(path string) {
	s.mu.Lock()
	s.bundledBin = strings.TrimSpace(path)
	s.mu.Unlock()
}

func (s *Supervisor) ClearVersionCache() {
	s.verCacheMu.Lock()
	s.verPath = ""
	s.verMtime = 0
	s.verSize = 0
	s.verCacheMu.Unlock()
	s.mu.Lock()
	s.version = ""
	s.versionTag = ""
	s.mu.Unlock()
}

func (s *Supervisor) SetOnRawPrivCached(fn func(avail bool, reason string)) {
	s.mu.Lock()
	s.onRawPrivCached = fn
	s.mu.Unlock()
}

func (s *Supervisor) recordRawPrivDenied(reason string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "permission denied"
	}
	s.mu.Lock()
	if s.lastSettings.RawPrivChecked && !s.lastSettings.RawPrivAvailable && s.lastSettings.RawPrivReason == reason {
		s.mu.Unlock()
		return
	}
	s.lastSettings.RawPrivChecked = true
	s.lastSettings.RawPrivAvailable = false
	s.lastSettings.RawPrivReason = reason
	cb := s.onRawPrivCached
	s.mu.Unlock()

	if ds, err := LoadAppSettings(s.dataDir); err == nil {
		if !ds.RawPrivChecked || ds.RawPrivAvailable || ds.RawPrivReason != reason {
			ds.RawPrivChecked = true
			ds.RawPrivAvailable = false
			ds.RawPrivReason = reason
			_ = SaveAppSettings(s.dataDir, ds)
		}
	}
	if cb != nil {
		cb(false, reason)
	}
}

type privDetectWriter struct {
	dst      io.Writer
	detected bool
	mu       sync.Mutex
	onDeny   func(reason string)
}

func (w *privDetectWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	check := !w.detected
	w.mu.Unlock()
	if check {
		if m := fakeTCPUnavailRe.FindSubmatch(p); len(m) == 2 {
			w.mu.Lock()
			first := !w.detected
			w.detected = true
			w.mu.Unlock()
			if first && w.onDeny != nil {
				w.onDeny(string(m[1]))
			}
		}
	}
	return w.dst.Write(p)
}

func ExtractVersionTag(raw string) string {
	// Match full semver including optional prerelease (e.g. v3.0.0-demo)
	m := semverFullRe.FindString(raw)
	if m != "" {
		return m
	}
	return semverRe.FindString(raw)
}

func IsOlderVersion(cur, want string) bool {
	if strings.TrimSpace(cur) == "" || strings.TrimSpace(want) == "" {
		return false
	}
	return compareSemver(cur, want) < 0
}

func isLegacyBinName(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return strings.Contains(base, "kcp-over-tcp") || strings.Contains(base, "kcpovertcp")
}

func (s *Supervisor) ManagedCoreBinaryPath() string {
	name := "kot"
	if runtime.GOOS == "windows" {
		name = "kot.exe"
	}
	return filepath.Join(s.dataDir, "bin", name)
}

func (s *Supervisor) FindBinary(override string) (string, bool) {
	if p := strings.TrimSpace(override); p != "" {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, isLegacyBinName(p)
		}
		return "", false
	}
	var names []string
	switch runtime.GOOS {
	case "windows":
		names = []string{"kot.exe", "kot-windows-amd64.exe", "kcp-over-tcp.exe"}
	case "android":
		names = []string{"libkot.so", "kot", "libkcpovertcp.so"}
	default:
		names = []string{"kot", "libkot.so", "kcp-over-tcp"}
	}

	// Locate bundled binary (explicit -kot-bin flag or next to kotctl executable).
	var bundled string
	s.mu.RLock()
	hint := s.bundledBin
	s.mu.RUnlock()
	if hint != "" {
		if fi, err := os.Stat(hint); err == nil && !fi.IsDir() {
			bundled = hint
		}
	}
	if bundled == "" {
		if exe, err := os.Executable(); err == nil {
			d := filepath.Dir(exe)
			for _, dir := range []string{d, filepath.Join(d, "bin"), filepath.Join(d, "binaries")} {
				for _, n := range names {
					cand := filepath.Join(dir, n)
					if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
						bundled = cand
						break
					}
				}
				if bundled != "" {
					break
				}
			}
		}
	}

	// On desktop, check if a newer user-updated core binary exists in <dataDir>/bin/.
	if runtime.GOOS != "android" {
		managed := s.ManagedCoreBinaryPath()
		if mfi, merr := os.Stat(managed); merr == nil && !mfi.IsDir() {
			if bundled == "" {
				return managed, false
			}
			// Compare versions (and mtime on tie) so an older managed binary never shadows a newer full-app upgrade.
			_, mTag := s.probeVersionRaw(managed)
			_, bTag := s.probeVersionRaw(bundled)
			cmp := compareSemver(mTag, bTag)
			if cmp > 0 {
				return managed, false
			}
			if cmp == 0 {
				if bfi, berr := os.Stat(bundled); berr == nil && mfi.ModTime().After(bfi.ModTime()) {
					return managed, false
				}
			}
		}
	}
	if bundled != "" {
		return bundled, isLegacyBinName(bundled)
	}

	var dirs []string
	dirs = append(dirs, filepath.Join(s.dataDir, "bin"), s.dataDir)
	if runtime.GOOS == "windows" {
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		dirs = append(dirs, filepath.Join(pd, "kot"), filepath.Join(pd, "kcp-over-tcp"))
	}
	for _, d := range dirs {
		for _, n := range names {
			cand := filepath.Join(d, n)
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				return cand, isLegacyBinName(cand)
			}
		}
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p, isLegacyBinName(p)
		}
	}
	return "", false
}

func (s *Supervisor) probeVersionRaw(bin string) (string, string) {
	if bin == "" {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "version")
	HideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		cmd2 := exec.CommandContext(ctx, bin, "--version")
		HideCmdWindow(cmd2)
		out, err = cmd2.Output()
		if err != nil {
			return "", ""
		}
	}
	ver := strings.TrimSpace(string(out))
	return ver, ExtractVersionTag(ver)
}

func (s *Supervisor) probeVersion(bin string) (string, string) {
	if bin == "" {
		return "", ""
	}
	fi, err := os.Stat(bin)
	if err != nil || fi.IsDir() {
		return "", ""
	}
	mtime := fi.ModTime().UnixNano()
	size := fi.Size()

	s.verCacheMu.Lock()
	defer s.verCacheMu.Unlock()
	if s.verPath == bin && s.verMtime == mtime && s.verSize == size && s.version != "" {
		return s.version, s.versionTag
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "version")
	HideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		// Fallback for legacy kcp-over-tcp v1.x
		cmd2 := exec.CommandContext(ctx, bin, "--version")
		HideCmdWindow(cmd2)
		out, err = cmd2.Output()
		if err != nil {
			return "", ""
		}
	}
	ver := strings.TrimSpace(string(out))
	tag := ExtractVersionTag(ver)
	s.verPath = bin
	s.verMtime = mtime
	s.verSize = size
	s.mu.Lock()
	s.version = ver
	s.versionTag = tag
	s.mu.Unlock()
	return ver, tag
}

func (s *Supervisor) Status(overridePath string) CoreStatus {
	s.mu.RLock()
	st := CoreStatus{
		State:              s.state,
		Error:              s.lastErr,
		PID:                s.pid,
		BinaryPath:         s.binPath,
		IsLegacyCore:       s.isLegacy,
		RunningAsRoot:      s.asRoot,
		Version:            s.version,
		VersionTag:         s.versionTag,
		RecommendedVersion: RecommendedCoreVersion,
	}
	s.mu.RUnlock()

	if st.State != StateRunning && st.State != StateStarting {
		bin, legacy := s.FindBinary(overridePath)
		st.BinaryPath = bin
		st.IsLegacyCore = legacy
	} else if st.BinaryPath == "" {
		bin, legacy := s.FindBinary(overridePath)
		st.BinaryPath = bin
		st.IsLegacyCore = legacy
	}
	if st.BinaryPath != "" {
		if _, err := os.Stat(st.BinaryPath); err == nil {
			st.Found = true
			ver, tag := s.probeVersion(st.BinaryPath)
			if ver != "" {
				st.Version = ver
				st.VersionTag = tag
			}
		}
	}
	if st.VersionTag != "" {
		st.UpdateRecommended = IsOlderVersion(st.VersionTag, RecommendedCoreVersion)
	}
	return st
}

func (s *Supervisor) pidFilePath() string {
	return filepath.Join(s.dataDir, "kot.pid")
}

func (s *Supervisor) runtimeConfigPath() string {
	return filepath.Join(s.dataDir, "client.runtime.yaml")
}

// selectRuntimeEndpoints filters endpoints to enabled servers only, and in
// SingleActiveMode (default on Android & iOS) keeps only the single active server
// so kot opens 1 pool instead of N pools (dramatically lower CPU, RAM & battery).
func selectRuntimeEndpoints(cfg KotConfig, settings AppSettings) ([]EndpointConfig, bool) {
	enabled := make([]EndpointConfig, 0, len(cfg.Endpoints))
	for _, ep := range cfg.Endpoints {
		if settings.IsNodeEnabled(ep.Name) {
			enabled = append(enabled, ep)
		}
	}
	if len(enabled) == 0 {
		return nil, settings.IsSingleActiveMode()
	}
	if settings.IsSingleActiveMode() {
		if settings.ActiveNode != "" {
			for _, ep := range enabled {
				if strings.EqualFold(ep.Name, settings.ActiveNode) {
					return []EndpointConfig{ep}, true
				}
			}
		}
		return []EndpointConfig{enabled[0]}, true
	}
	return enabled, false
}

func (s *Supervisor) ActualMixedListen(fallback string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.actualMixedListen != "" {
		return s.actualMixedListen
	}
	return fallback
}

func (s *Supervisor) ActualProviderListen(fallback string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.actualProviderListen != "" {
		return s.actualProviderListen
	}
	return fallback
}

func pickFreePortIfBusy(listen string, isUDP bool) (string, bool) {
	addr := strings.TrimSpace(listen)
	if addr == "" {
		return "", false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr, false
	}
	probeAddr := addr
	if host == "0.0.0.0" || host == "" {
		probeAddr = "127.0.0.1:" + strings.TrimPrefix(addr, host+":")
	}
	if isUDP {
		if pc, uerr := net.ListenPacket("udp", probeAddr); uerr == nil {
			_ = pc.Close()
			return addr, false
		}
		pc, uerr := net.ListenPacket("udp", net.JoinHostPort(host, "0"))
		if uerr != nil {
			return addr, false
		}
		free := pc.LocalAddr().String()
		_ = pc.Close()
		return free, true
	}
	if ln, terr := net.Listen("tcp", probeAddr); terr == nil {
		_ = ln.Close()
		return addr, false
	}
	bindHost := host
	if bindHost == "" {
		bindHost = "127.0.0.1"
	}
	ln, terr := net.Listen("tcp", net.JoinHostPort(bindHost, "0"))
	if terr != nil {
		return addr, false
	}
	free := ln.Addr().String()
	_ = ln.Close()
	return free, true
}

func downgradeUnprivilegedWindowsTransport(rt *KotConfig) bool {
	if rt == nil {
		return false
	}
	changed := false
	if strings.EqualFold(strings.TrimSpace(rt.Transport), "faketcp") {
		rt.Transport = "auto"
		changed = true
	}
	for i := range rt.Endpoints {
		if strings.EqualFold(strings.TrimSpace(rt.Endpoints[i].Transport), "faketcp") {
			rt.Endpoints[i].Transport = "auto"
			changed = true
		}
	}
	return changed
}

// prepareRuntimeConfig writes client.runtime.yaml containing only the enabled
// (or single active on mobile) endpoints while leaving client.yaml intact.
// It also auto-shifts local listener ports if another app holds e.g. :7890.
func (s *Supervisor) prepareRuntimeConfig(cfg KotConfig, settings AppSettings, resolvePorts bool) (string, int, error) {
	selected, single := selectRuntimeEndpoints(cfg, settings)
	if len(selected) == 0 {
		return "", 0, errors.New("没有启用的节点，请先在「节点」页启用至少一个节点")
	}
	rt := cfg
	rt.Endpoints = make([]EndpointConfig, len(selected))
	copy(rt.Endpoints, selected)
	for i := range rt.Endpoints {
		if grp := strings.TrimSpace(settings.NodeGroups[rt.Endpoints[i].Name]); grp != "" {
			rt.Endpoints[i].Group = grp
		}
	}
	if single {
		rt.Routing.Balancer = "fallback"
	}
	if (runtime.GOOS == "windows" || runtime.GOOS == "darwin") && !IsPrivileged() {
		if downgradeUnprivilegedWindowsTransport(&rt) {
			if runtime.GOOS == "darwin" {
				s.logs.Add("kotctl", "macOS 非 root 模式，运行时已将 Fake-TCP 自动降级为免提权模式（Tier-2 UDP -> Tier-3 XHTTP）")
			} else {
				s.logs.Add("kotctl", "未获取 Windows 管理员权限，运行时已将 Fake-TCP 降级为自动模式（Tier-2 UDP -> Tier-3 XHTTP）")
			}
		}
	}
	if resolvePorts {
		if rt.Mixed.Listen != "" {
			if next, shifted := pickFreePortIfBusy(rt.Mixed.Listen, false); shifted {
				s.logs.Add("kotctl", fmt.Sprintf("mixed port %s occupied; switched runtime to %s", rt.Mixed.Listen, next))
				rt.Mixed.Listen = next
			}
		}
		if rt.DNS.Listen != "" {
			if next, shifted := pickFreePortIfBusy(rt.DNS.Listen, true); shifted {
				s.logs.Add("kotctl", fmt.Sprintf("dns port %s occupied; switched runtime to %s", rt.DNS.Listen, next))
				rt.DNS.Listen = next
			}
		}
		if rt.ClashProvider.Listen != "" {
			if next, shifted := pickFreePortIfBusy(rt.ClashProvider.Listen, false); shifted {
				s.logs.Add("kotctl", fmt.Sprintf("provider port %s occupied; switched runtime to %s", rt.ClashProvider.Listen, next))
				rt.ClashProvider.Listen = next
			}
		}
		s.mu.Lock()
		s.actualMixedListen = rt.Mixed.Listen
		s.actualDNSListen = rt.DNS.Listen
		s.actualProviderListen = rt.ClashProvider.Listen
		s.mu.Unlock()
	} else {
		s.mu.RLock()
		if s.actualMixedListen != "" {
			rt.Mixed.Listen = s.actualMixedListen
		}
		if s.actualDNSListen != "" {
			rt.DNS.Listen = s.actualDNSListen
		}
		if s.actualProviderListen != "" {
			rt.ClashProvider.Listen = s.actualProviderListen
		}
		s.mu.RUnlock()
	}
	rtPath := s.runtimeConfigPath()
	if _, err := SaveKotConfig(rtPath, rt); err != nil {
		return "", 0, fmt.Errorf("写入运行时配置失败: %w", err)
	}
	return rtPath, len(selected), nil
}

// terminatePID kills a verified kot/libkot.so PID gracefully then forcefully.
func (s *Supervisor) terminatePID(pid int) {
	if pid <= 0 || pid == os.Getpid() {
		return
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "android" {
		cmdRaw, cerr := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if cerr != nil {
			return
		}
		cmdline := strings.ToLower(string(cmdRaw))
		if !strings.Contains(cmdline, "libkot.so") && !strings.Contains(cmdline, "/kot\x00") {
			return
		}
	} else if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		if !IsKotPID(pid) {
			return
		}
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	if SignalTerminate(proc) {
		for i := 0; i < 12; i++ {
			time.Sleep(80 * time.Millisecond)
			if runtime.GOOS == "linux" || runtime.GOOS == "android" {
				if _, e := os.Stat(fmt.Sprintf("/proc/%d", pid)); e != nil {
					break
				}
			}
		}
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "android" {
		if _, e := os.Stat(fmt.Sprintf("/proc/%d", pid)); e == nil {
			_ = proc.Kill()
			time.Sleep(120 * time.Millisecond)
		}
	} else if runtime.GOOS == "windows" {
		_ = proc.Kill()
		time.Sleep(120 * time.Millisecond)
	}
	s.logs.Add("kotctl", fmt.Sprintf("cleaned up stale kot process (PID=%d)", pid))
}

// cleanupStaleProcess terminates any orphaned kot / libkot.so instance (both from
// kot.pid and by scanning /proc on Linux/Android after APK reinstall/upgrade).
func (s *Supervisor) cleanupStaleProcess() {
	pf := s.pidFilePath()
	seen := map[int]bool{}
	if raw, err := os.ReadFile(pf); err == nil {
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && pid > 0 {
			seen[pid] = true
			s.terminatePID(pid)
		}
		_ = os.Remove(pf)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "android" {
		entries, err := os.ReadDir("/proc")
		if err == nil {
			myPID := os.Getpid()
			for _, ent := range entries {
				if !ent.IsDir() {
					continue
				}
				pid, perr := strconv.Atoi(ent.Name())
				if perr != nil || pid <= 0 || pid == myPID || seen[pid] {
					continue
				}
				cmdRaw, cerr := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
				if cerr != nil {
					continue
				}
				cmdLow := strings.ToLower(string(cmdRaw))
				if strings.Contains(cmdLow, "libkot.so") {
					s.terminatePID(pid)
				}
			}
		}
	}
}

func (s *Supervisor) Start(settings AppSettings) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.RLock()
	cur := s.state
	s.mu.RUnlock()
	if cur == StateRunning || cur == StateStarting {
		return nil
	}
	// Clean up any orphaned libkot.so / kot holding 127.0.0.1:7890 before starting.
	s.cleanupStaleProcess()
	bin, legacy := s.FindBinary(settings.KotBinaryPath)
	if bin == "" {
		err := errors.New("未找到 kot 核心二进制（kot / kot.exe / libkot.so）")
		s.mu.Lock()
		s.state = StateError
		s.lastErr = err.Error()
		s.mu.Unlock()
		return err
	}
	cfg, _, exists, err := LoadKotConfig(settings.KotConfigPath)
	if err != nil {
		return fmt.Errorf("读取配置失败: %w", err)
	}
	if !exists {
		return errors.New("尚未创建 client.yaml，请先添加至少一个节点")
	}
	if err := cfg.Validate(true); err != nil {
		s.mu.Lock()
		s.state = StateError
		s.lastErr = err.Error()
		s.mu.Unlock()
		return err
	}
	rtPath, activeCnt, err := s.prepareRuntimeConfig(cfg, settings, true)
	if err != nil {
		s.mu.Lock()
		s.state = StateError
		s.lastErr = err.Error()
		s.mu.Unlock()
		return err
	}

	ver, tag := s.probeVersion(bin)
	skipRootRetry := settings.RawPrivChecked && !settings.RawPrivAvailable && strings.HasPrefix(settings.RawPrivReason, "root su unavailable:")
	useRoot := runtime.GOOS == "android" && settings.AndroidUseRoot && !IsPrivileged() && !skipRootRetry &&
		(cfg.Transport == "" || cfg.Transport == "auto" || cfg.Transport == "faketcp")
	effectivePriv := IsPrivileged() || useRoot
	if (runtime.GOOS == "windows" || runtime.GOOS == "darwin") && cfg.TUN.Enabled && !effectivePriv {
		errMsg := "Windows 启用 TUN 虚拟网卡需要管理员权限，请以管理员身份重新启动 kot-client"
		if runtime.GOOS == "darwin" {
			errMsg = "macOS 启用 TUN 虚拟网卡需要管理员权限，请使用 sudo 运行或切换为免提权的系统代理模式"
		}
		err := errors.New(errMsg)
		s.mu.Lock()
		s.state = StateError
		s.lastErr = err.Error()
		s.mu.Unlock()
		s.logs.Add("kotctl", err.Error())
		return err
	}
	wintunPath := ""
	if runtime.GOOS == "windows" {
		wp, werr := ensureWintunDLL(context.Background(), s.dataDir, bin, cfg.TUN.Enabled, func(msg string) {
			s.logs.Add("kotctl", msg)
		})
		if werr != nil {
			s.mu.Lock()
			s.state = StateError
			s.lastErr = werr.Error()
			s.mu.Unlock()
			s.logs.Add("kotctl", werr.Error())
			return werr
		}
		wintunPath = wp
	}
	unprivDesktopDowngrade := (runtime.GOOS == "windows" || runtime.GOOS == "darwin") && !effectivePriv
	skipRawProbe := unprivDesktopDowngrade || (!effectivePriv && settings.RawPrivChecked && !settings.RawPrivAvailable)
	skipRawReason := settings.RawPrivReason
	if unprivDesktopDowngrade {
		if runtime.GOOS == "darwin" {
			skipRawReason = "macOS 未授予 root 权限，自动降级至 Tier-2 UDP / Tier-3 XHTTP"
		} else {
			skipRawReason = "Windows 未授予管理员权限，自动降级至 Tier-2 UDP / Tier-3 XHTTP"
		}
	}

	autoFW := effectivePriv && cfg.Transport != "udp" && cfg.Transport != "xhttp"
	fwBack := "auto"
	if runtime.GOOS == "windows" {
		fwBack = "netsh"
	}
	coreArgs := []string{
		"client",
		"-c", rtPath,
		fmt.Sprintf("--auto-firewall=%v", autoFW),
		"--firewall-backend", fwBack,
		"--stats-interval", "30s",
	}

	var cmd *exec.Cmd
	if useRoot {
		quoted := shellQuote(bin)
		for _, a := range coreArgs {
			quoted += " " + shellQuote(a)
		}
		cmd = exec.Command("su", "-c", quoted)
	} else {
		cmd = exec.Command(bin, coreArgs...)
		var extraEnv []string
		if skipRawProbe {
			extraEnv = append(extraEnv,
				"KOT_SKIP_RAW_PROBE=1",
				"KOT_SKIP_RAW_PROBE_REASON="+skipRawReason,
			)
		}
		if wintunPath != "" {
			extraEnv = append(extraEnv, "KOT_WINTUN_DLL="+wintunPath)
		}
		if runtime.GOOS == "android" && strings.TrimSpace(settings.AndroidDNS) != "" {
			extraEnv = append(extraEnv, "KOT_DNS_SERVERS="+settings.AndroidDNS)
		}
		if len(extraEnv) > 0 {
			cmd.Env = append(os.Environ(), extraEnv...)
		}
	}
	HideCmdWindow(cmd)
	attachParentDeathSignal(cmd)
	var w io.Writer = s.logs.Writer("kot")
	if !effectivePriv && !skipRawProbe && runtime.GOOS != "windows" {
		w = &privDetectWriter{dst: w, onDeny: s.recordRawPrivDenied}
	}
	cmd.Stdout = w
	cmd.Stderr = w

	s.mu.Lock()
	s.state = StateStarting
	s.lastErr = ""
	s.binPath = bin
	s.isLegacy = legacy
	s.asRoot = effectivePriv
	if ver != "" {
		s.version = ver
		s.versionTag = tag
	}
	s.mu.Unlock()

	done := make(chan struct{})
	startCh := make(chan error, 1)
	go func(c *exec.Cmd, ch chan struct{}) {
		// Pin this goroutine's OS thread so Linux/Android Pdeathsig fires only when
		// kotctl itself exits, never when an ephemeral Go worker thread terminates.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(ch)
		if serr := c.Start(); serr != nil {
			startCh <- serr
			return
		}
		startCh <- nil
		err := c.Wait()
		var shouldRestart bool
		var restartDelay time.Duration
		var restartSettings AppSettings
		var attempt int
		s.mu.Lock()
		if s.cmd == c {
			uptime := time.Since(s.startedAt)
			s.cmd = nil
			s.doneCh = nil
			s.pid = 0
			if err != nil && s.state != StateStopped {
				s.state = StateError
				s.lastErr = err.Error()
				s.logs.Add("kot", "exited with error: "+err.Error())
			} else if s.state != StateStopped {
				s.state = StateStopped
				s.logs.Add("kot", "exited unexpectedly")
			} else {
				s.logs.Add("kot", "stopped")
			}
			// Auto-restart watchdog for unexpected exits (e.g. Android OOM / transient crash).
			if s.desiredRunning {
				if uptime > 30*time.Second {
					s.crashCount = 0
				}
				if s.crashCount < 5 {
					s.crashCount++
					attempt = s.crashCount
					restartDelay = time.Duration(1<<uint(attempt-1)) * time.Second
					if restartDelay > 15*time.Second {
						restartDelay = 15 * time.Second
					}
					restartSettings = s.lastSettings
					shouldRestart = true
				} else {
					s.desiredRunning = false
					s.logs.Add("kotctl", "kot exited repeatedly (5x); auto-restart paused")
				}
			}
		}
		s.mu.Unlock()
		if shouldRestart {
			s.logs.Add("kotctl", fmt.Sprintf("restarting kot in %s (attempt %d/5)...", restartDelay, attempt))
			time.Sleep(restartDelay)
			s.mu.RLock()
			stillDesired := s.desiredRunning && s.cmd == nil
			s.mu.RUnlock()
			if stillDesired {
				if rerr := s.Start(restartSettings); rerr != nil {
					s.logs.Add("kotctl", "auto-restart failed: "+rerr.Error())
				}
			}
		}
	}(cmd, done)

	if err := <-startCh; err != nil {
		if useRoot {
			s.recordRawPrivDenied("root su unavailable: " + err.Error())
		}
		s.mu.Lock()
		s.state = StateError
		s.lastErr = err.Error()
		s.mu.Unlock()
		s.logs.Add("kot", "failed to start: "+err.Error())
		return err
	}

	s.mu.Lock()
	s.cmd = cmd
	s.doneCh = done
	s.pid = cmd.Process.Pid
	s.state = StateRunning
	s.desiredRunning = true
	s.lastSettings = settings
	s.startedAt = time.Now()
	s.mu.Unlock()
	pidPath := s.pidFilePath()
	_ = os.WriteFile(pidPath, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	MatchParentDirOwnership(pidPath)

	modeDesc := "unprivileged"
	if effectivePriv {
		modeDesc = "privileged"
	} else if skipRawProbe {
		modeDesc = "unprivileged/cached"
	}
	s.logs.Add("kot", fmt.Sprintf("started %s %s (%s, endpoints=%d/%d, auto_fw=%v, PID=%d)", filepath.Base(bin), tag, modeDesc, activeCnt, len(cfg.Endpoints), autoFW, cmd.Process.Pid))

	select {
	case <-done:
		s.mu.RLock()
		errMsg := s.lastErr
		s.mu.RUnlock()
		if errMsg == "" {
			errMsg = "kot 启动后立即退出，请查看实时日志"
		}
		if useRoot {
			low := strings.ToLower(errMsg)
			if strings.Contains(low, "permission denied") || strings.Contains(low, "not found") || strings.Contains(low, "exit status 1") || strings.Contains(low, "exit status 13") {
				s.recordRawPrivDenied("root su unavailable: " + errMsg)
			}
		}
		return errors.New(errMsg)
	case <-time.After(350 * time.Millisecond):
		return nil
	}
}

func (s *Supervisor) HotReload(settings AppSettings) error {
	s.mu.RLock()
	cmd := s.cmd
	st := s.state
	asRoot := s.asRoot
	prov := s.actualProviderListen
	s.mu.RUnlock()
	if st != StateRunning || cmd == nil || cmd.Process == nil {
		return nil
	}
	cfg, _, exists, err := LoadKotConfig(settings.KotConfigPath)
	if err == nil && exists {
		if _, _, rerr := s.prepareRuntimeConfig(cfg, settings, false); rerr != nil {
			return rerr
		}
		if prov == "" {
			prov = cfg.ClashProvider.Listen
		}
	}
	// Prefer zero-downtime loopback HTTP POST /reload (works on Windows, Linux,
	// macOS, and Android without dropping active WebSockets or re-applying firewall).
	if prov != "" && s.tryHTTPReload(prov) {
		s.logs.Add("kotctl", "sent zero-downtime HTTP hot-reload to kot")
		return nil
	}
	// Fallback on Unix/non-root: SIGHUP triggers kot v3.0.0 zero-downtime hot reload.
	if !asRoot && SignalReload(cmd.Process) {
		s.logs.Add("kotctl", "sent SIGHUP hot-reload to kot")
		return nil
	}
	return s.Restart(settings)
}

func (s *Supervisor) tryHTTPReload(providerListen string) bool {
	addr := strings.TrimSpace(providerListen)
	if addr == "" {
		return false
	}
	if host, port, err := net.SplitHostPort(addr); err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
		addr = net.JoinHostPort("127.0.0.1", port)
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/reload", nil)
	if err != nil {
		return false
	}
	cli := &http.Client{Timeout: 2500 * time.Millisecond}
	resp, err := cli.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (s *Supervisor) Stop() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	c := s.cmd
	done := s.doneCh
	wasPriv := s.asRoot
	mixedAddr := s.actualMixedListen
	s.desiredRunning = false
	s.crashCount = 0
	s.state = StateStopped
	s.cmd = nil
	s.doneCh = nil
	s.pid = 0
	s.mu.Unlock()
	if c == nil || c.Process == nil {
		return nil
	}
	graceful := false
	if SignalTerminate(c.Process) && done != nil {
		select {
		case <-done:
			graceful = true
		case <-time.After(2500 * time.Millisecond):
		}
	}
	if !graceful {
		_ = c.Process.Kill()
		if done != nil {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		} else {
			_, _ = c.Process.Wait()
		}
		CleanupLocalSystemProxy(mixedAddr)
		if wasPriv {
			CleanupFirewallRules()
		}
	}
	_ = os.Remove(s.pidFilePath())
	return nil
}

func (s *Supervisor) Restart(settings AppSettings) error {
	_ = s.Stop()
	time.Sleep(250 * time.Millisecond)
	return s.Start(settings)
}

// FetchTelemetry queries kot v3.0.0's clash_provider /status.json endpoint.
func (s *Supervisor) FetchTelemetry(providerListen string) *KotStatusSnapshot {
	listen := strings.TrimSpace(providerListen)
	if listen == "" {
		return nil
	}
	if strings.HasPrefix(listen, "0.0.0.0:") {
		listen = "127.0.0.1:" + strings.TrimPrefix(listen, "0.0.0.0:")
	} else if strings.HasPrefix(listen, "[::]:") {
		listen = "127.0.0.1:" + strings.TrimPrefix(listen, "[::]:")
	}
	url := "http://" + listen + "/status.json"
	resp, err := s.httpCli.Get(url)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var snap KotStatusSnapshot
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&snap); err != nil {
		return nil
	}
	return &snap
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
