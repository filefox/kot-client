package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"
	"gopkg.in/yaml.v3"
)

type PingResult struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	LatencyMs  int64  `json:"latency_ms"`
	Method     string `json:"method"`
	StatusCode int    `json:"status_code,omitempty"`
	Error      string `json:"error,omitempty"`
	CheckedAt  string `json:"checked_at"`
}

type ControlServer struct {
	dataDir   string
	listen    string
	token     string
	version   string
	logs      *LogBuffer
	sup       *Supervisor
	tunBridge *TunBridge
	updater   *Updater
	elevateFn func(startCore bool) (bool, bool, error)
	stopFn    func()

	mu        sync.RWMutex
	settings  AppSettings
	kotCfg    KotConfig
	kotExists bool
	latencies map[string]PingResult

	srv  *http.Server
	addr net.Addr
}

func NewControlServer(dataDir, listen, token, version string, logs *LogBuffer, sup *Supervisor, tunBridge *TunBridge) (*ControlServer, error) {
	_ = os.MkdirAll(dataDir, 0o755)
	ds, err := LoadAppSettings(dataDir)
	if err != nil {
		return nil, err
	}
	kc, _, exists, err := LoadKotConfig(ds.KotConfigPath)
	if err != nil {
		logs.Add("kotctl", "WARNING: parse client.yaml failed, using defaults: "+err.Error())
		kc = DefaultKotConfig()
		exists = false
	}
	cs := &ControlServer{
		dataDir:   dataDir,
		listen:    listen,
		token:     strings.TrimSpace(token),
		version:   version,
		logs:      logs,
		sup:       sup,
		tunBridge: tunBridge,
		settings:  ds,
		kotCfg:    kc,
		kotExists: exists,
		latencies: make(map[string]PingResult),
	}
	if ensureSeededRuleSets(dataDir, cs.settings.RuleSubscriptions) {
		_ = SaveAppSettings(dataDir, cs.settings)
		if exists {
			cs.syncRuleSetsFromSubscriptions(&cs.kotCfg, cs.settings.RuleSubscriptions)
			_, _ = SaveKotConfig(cs.settings.KotConfigPath, cs.kotCfg)
		}
	}
	if sup != nil {
		sup.SetOnRawPrivCached(func(avail bool, reason string) {
			cs.mu.Lock()
			cs.settings.RawPrivChecked = true
			cs.settings.RawPrivAvailable = avail
			cs.settings.RawPrivReason = reason
			cs.mu.Unlock()
		})
	}
	cs.updater = NewUpdater(UpdaterOptions{
		DataDir:       dataDir,
		ClientVersion: version,
	}, logs, sup, cs.Settings, func() string {
		cfg, _ := cs.KotConfig()
		if sup != nil {
			return sup.ActualMixedListen(cfg.Mixed.Listen)
		}
		return cfg.Mixed.Listen
	}, cs.SaveSettingsDirect)
	return cs, nil
}

func (s *ControlServer) SetUpdater(u *Updater) {
	if u != nil {
		s.updater = u
	}
}

func (s *ControlServer) SetElevateHandler(fn func(startCore bool) (bool, bool, error), stopFn func()) {
	s.elevateFn = fn
	s.stopFn = stopFn
}

func (s *ControlServer) SaveSettingsDirect(ds AppSettings) error {
	ds.Normalize(s.dataDir)
	if err := SaveAppSettings(s.dataDir, ds); err != nil {
		return err
	}
	s.mu.Lock()
	s.settings = ds
	s.mu.Unlock()
	return nil
}

func (s *ControlServer) Settings() AppSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

func (s *ControlServer) KotConfig() (KotConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.kotCfg, s.kotExists
}

func (s *ControlServer) Start(ctx context.Context) error {
	var (
		ln  net.Listener
		err error
	)
	attempts := 1
	if !strings.HasSuffix(s.listen, ":0") {
		attempts = 60
	}
	for i := 0; i < attempts; i++ {
		ln, err = net.Listen("tcp", s.listen)
		if err == nil {
			break
		}
		if i+1 < attempts {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if err != nil {
		return err
	}
	s.addr = ln.Addr()
	s.srv = &http.Server{Handler: s.corsAndAuth(s.routes())}
	go func() {
		<-ctx.Done()
		_ = s.srv.Close()
	}()
	go func() { _ = s.srv.Serve(ln) }()
	return nil
}

func (s *ControlServer) Addr() net.Addr { return s.addr }

func (s *ControlServer) Close() error {
	if s.srv == nil {
		return nil
	}
	return s.srv.Close()
}

func (s *ControlServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/logs", s.handleLogs)
	mux.HandleFunc("/api/logs/stream", s.handleLogsStream)
	mux.HandleFunc("/api/logs/clear", s.handleLogsClear)

	mux.HandleFunc("/api/control/start", s.handleStart)
	mux.HandleFunc("/api/control/stop", s.handleStop)
	mux.HandleFunc("/api/control/restart", s.handleRestart)
	mux.HandleFunc("/api/control/reload", s.handleReload)
	mux.HandleFunc("/api/control/mode", s.handleMode)
	mux.HandleFunc("/api/control/sysproxy", s.handleSysProxy)
	mux.HandleFunc("/api/control/transport", s.handleTransport)
	mux.HandleFunc("/api/control/active-node", s.handleActiveNode)
	mux.HandleFunc("/api/control/wait-ready", s.handleWaitReady)
	mux.HandleFunc("/api/control/elevate", s.handleElevate)
	mux.HandleFunc("/api/tun/detach", s.handleTunDetach)

	mux.HandleFunc("/api/settings", s.handleSettings)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/endpoints", s.handleEndpoints)
	mux.HandleFunc("/api/endpoints/toggle", s.handleEndpointToggle)
	mux.HandleFunc("/api/endpoints/", s.handleEndpointItem)
	mux.HandleFunc("/api/uri/import", s.handleURIImport)
	mux.HandleFunc("/api/uri/export/", s.handleURIExport)
	mux.HandleFunc("/api/cf/import", s.handleCFImport)
	mux.HandleFunc("/api/cf/export", s.handleCFExport)

	mux.HandleFunc("/api/tools/generate", s.handleGenerate)
	mux.HandleFunc("/api/tools/interfaces", s.handleInterfaces)
	mux.HandleFunc("/api/tools/ping", s.handlePing)
	mux.HandleFunc("/api/tools/ping-all", s.handlePingAll)
	mux.HandleFunc("/api/tools/cf-probe", s.handleCFProbe)
	mux.HandleFunc("/api/rules/import-clash", s.handleImportClashRules)
	mux.HandleFunc("/api/rules/subscriptions", s.handleRuleSubscriptions)
	mux.HandleFunc("/api/rules/subscriptions/update", s.handleRuleSubscriptionsUpdate)

	mux.HandleFunc("/api/update/status", s.handleUpdateStatus)
	mux.HandleFunc("/api/update/check", s.handleUpdateCheck)
	mux.HandleFunc("/api/update/download", s.handleUpdateDownload)
	mux.HandleFunc("/api/update/apply", s.handleUpdateApply)
	mux.HandleFunc("/api/update/ignore", s.handleUpdateIgnore)
	return mux
}

func (s *ControlServer) corsAndAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			// Allow Tauri v2 WebView origins and local dev origins.
			if strings.HasPrefix(origin, "tauri://") ||
				strings.HasPrefix(origin, "http://tauri.localhost") ||
				strings.HasPrefix(origin, "https://tauri.localhost") ||
				strings.HasPrefix(origin, "http://127.0.0.1") ||
				strings.HasPrefix(origin, "http://localhost") {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Kot-Token")
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if s.token != "" && r.URL.Path != "/api/health" {
			got := r.Header.Get("X-Kot-Token")
			if got == "" {
				got = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			}
			if got == "" {
				got = r.URL.Query().Get("token")
			}
			if got != s.token {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 4*1024*1024)).Decode(dst)
}

func (s *ControlServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": s.version})
}

func (s *ControlServer) handleStatus(w http.ResponseWriter, _ *http.Request) {
	ds := s.Settings()
	kc, exists := s.KotConfig()
	coreSt := s.sup.Status(ds.KotBinaryPath)
	var tel *KotStatusSnapshot
	if coreSt.State == StateRunning {
		tel = s.sup.FetchTelemetry(s.sup.ActualProviderListen(kc.ClashProvider.Listen))
	}
	s.mu.RLock()
	lats := make(map[string]PingResult, len(s.latencies))
	for k, v := range s.latencies {
		lats[k] = v
	}
	s.mu.RUnlock()
	connectedEps, _ := selectRuntimeEndpoints(kc, ds)

	tunActive := s.tunBridge != nil && s.tunBridge.Active()
	if tel != nil && tel.Routing != nil && tel.Routing.TUNActive {
		tunActive = true
	}

	var updSnap *UpdateStatusSnapshot
	if s.updater != nil {
		st := s.updater.Status()
		updSnap = &st
	}
	cfDomains := kc.XHTTP.CFDynamic.ResolvedDomains()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        s.version,
		"client_version": version,
		"data_dir":       s.dataDir,
		"config_exists":  exists,
		"env":            DetectEnv(),
		"core":           coreSt,
		"telemetry":      tel,
		"tun_active":     tunActive,
		"settings":       ds,
		"update":         updSnap,
		"config_summary": map[string]any{
			"mode":               kc.Routing.Mode,
			"balancer":           kc.Routing.Balancer,
			"transport":          kc.Transport,
			"mixed_listen":       s.sup.ActualMixedListen(kc.Mixed.Listen),
			"dns_listen":         kc.DNS.Listen,
			"fake_ip":            kc.DNS.FakeIP != nil && *kc.DNS.FakeIP,
			"sysproxy":           kc.SysProxy.Enabled,
			"tun_enabled":        kc.TUN.Enabled,
			"provider":           kc.ClashProvider.Listen,
			"rule_count":         len(kc.Routing.Rules) + len(kc.Routing.RuleSets),
			"direct_domain":      len(kc.Routing.DirectDomains),
			"proxy_domain":       len(kc.Routing.ProxyDomains),
			"cf_enabled":         kc.XHTTP.CFDynamic.IsEnabled(),
			"cf_domain_count":    len(cfDomains),
			"cf_preferred_count": len(kc.XHTTP.CFDynamic.PreferredIPs),
			"cf_origin_port":     kc.XHTTP.CFDynamic.OriginPort,
			"cf_auto_select":       kc.XHTTP.CFDynamic.AutoSelectIP == nil || *kc.XHTTP.CFDynamic.AutoSelectIP,
			"active_node":          ds.ActiveNode,
			"single_active_mode":   ds.IsSingleActiveMode(),
			"total_node_count":     len(kc.Endpoints),
			"enabled_node_count":   countEnabledNodes(kc.Endpoints, ds),
			"connected_node_count": len(connectedEps),
		},
		"endpoints": kc.Endpoints,
		"latencies": lats,
	})
}

func (s *ControlServer) handleLogs(w http.ResponseWriter, r *http.Request) {
	limit := 300
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": s.logs.Recent(limit)})
}

func (s *ControlServer) handleLogsClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.logs.Clear()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *ControlServer) handleLogsStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	ch, unsub := s.logs.Subscribe()
	defer unsub()
	for {
		select {
		case <-r.Context().Done():
			return
		case entry, open := <-ch:
			if !open {
				return
			}
			b, err := json.Marshal(entry)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			fl.Flush()
		}
	}
}

func needsCoreFullRestart(prev, next KotConfig) bool {
	return !reflect.DeepEqual(prev.TUN, next.TUN) ||
		!reflect.DeepEqual(prev.SysProxy, next.SysProxy) ||
		!reflect.DeepEqual(prev.Mixed, next.Mixed) ||
		!reflect.DeepEqual(prev.DNS, next.DNS) ||
		!reflect.DeepEqual(prev.TProxy, next.TProxy)
}

func (s *ControlServer) saveAndMaybeReload(kc KotConfig, reload bool) ([]byte, error) {
	ds := s.Settings()
	raw, err := SaveKotConfig(ds.KotConfigPath, kc)
	if err != nil {
		return nil, err
	}
	kc.Normalize()
	s.mu.Lock()
	prevCfg := s.kotCfg
	s.kotCfg = kc
	s.kotExists = true
	s.mu.Unlock()
	if s.tunBridge != nil {
		s.tunBridge.UpdateMixedListen(s.sup.ActualMixedListen(kc.Mixed.Listen))
	}
	if reload {
		var rerr error
		if needsCoreFullRestart(prevCfg, kc) && s.sup.Status(ds.KotBinaryPath).State == StateRunning {
			rerr = s.sup.Restart(ds)
		} else {
			rerr = s.sup.HotReload(ds)
		}
		if rerr != nil {
			return raw, rerr
		}
		if s.tunBridge != nil {
			s.tunBridge.UpdateMixedListen(s.sup.ActualMixedListen(kc.Mixed.Listen))
		}
	}
	return raw, nil
}

func (s *ControlServer) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ds := s.Settings()
	kc, exists := s.KotConfig()
	if !exists || len(kc.Endpoints) == 0 {
		writeErr(w, http.StatusBadRequest, "请先添加至少一个节点再启动")
		return
	}
	if s.tunBridge != nil {
		s.tunBridge.UpdateMixedListen(kc.Mixed.Listen)
	}
	if err := s.sup.Start(ds); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.tunBridge != nil {
		s.tunBridge.UpdateMixedListen(s.sup.ActualMixedListen(kc.Mixed.Listen))
	}
	if ds.UserStoppedCore {
		ds.UserStoppedCore = false
		_ = s.SaveSettingsDirect(ds)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *ControlServer) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.tunBridge != nil {
		s.tunBridge.Detach()
	}
	_ = s.sup.Stop()
	ds := s.Settings()
	if !ds.UserStoppedCore {
		ds.UserStoppedCore = true
		_ = s.SaveSettingsDirect(ds)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *ControlServer) handleRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.sup.Restart(s.Settings()); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.tunBridge != nil {
		kc, _ := s.KotConfig()
		s.tunBridge.UpdateMixedListen(s.sup.ActualMixedListen(kc.Mixed.Listen))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *ControlServer) handleReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.sup.HotReload(s.Settings()); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *ControlServer) handleMode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode string `json:"mode"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	m := strings.ToLower(strings.TrimSpace(body.Mode))
	if m != "rule" && m != "global" && m != "direct" {
		writeErr(w, http.StatusBadRequest, "mode 必须为 rule / global / direct")
		return
	}
	kc, _ := s.KotConfig()
	kc.Routing.Mode = m
	_, err := s.saveAndMaybeReload(kc, true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": m})
}

func (s *ControlServer) handleSysProxy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	kc, _ := s.KotConfig()
	kc.SysProxy.Enabled = body.Enabled
	_, err := s.saveAndMaybeReload(kc, true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": body.Enabled})
}

func (s *ControlServer) handleTransport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Transport string `json:"transport"`
		Index     *int   `json:"index,omitempty"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	t := strings.ToLower(strings.TrimSpace(body.Transport))
	allowEmpty := body.Index != nil
	if err := validateTransportName(t, allowEmpty); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	kc, _ := s.KotConfig()
	if body.Index != nil {
		idx := *body.Index
		if idx < 0 || idx >= len(kc.Endpoints) {
			writeErr(w, http.StatusNotFound, "endpoint not found")
			return
		}
		kc.Endpoints[idx].Transport = t
	} else {
		kc.Transport = t
	}
	_, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "transport": t, "index": body.Index})
}

func (s *ControlServer) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.Settings())
	case http.MethodPut:
		var ds AppSettings
		if err := decodeJSON(r, &ds); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		prev := s.Settings()
		if ds.AndroidUseRoot != prev.AndroidUseRoot {
			ds.RawPrivChecked = false
			ds.RawPrivAvailable = false
			ds.RawPrivReason = ""
		} else {
			ds.RawPrivChecked = prev.RawPrivChecked
			ds.RawPrivAvailable = prev.RawPrivAvailable
			ds.RawPrivReason = prev.RawPrivReason
		}
		if ds.AutoStartCore && !prev.AutoStartCore {
			ds.UserStoppedCore = false
		} else {
			ds.UserStoppedCore = prev.UserStoppedCore
		}
		ds.Normalize(s.dataDir)
		setAndroidDNSServers(ds.AndroidDNS)
		if err := SaveAppSettings(s.dataDir, ds); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.mu.Lock()
		s.settings = ds
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": ds})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *ControlServer) handleConfig(w http.ResponseWriter, r *http.Request) {
	ds := s.Settings()
	switch r.Method {
	case http.MethodGet:
		kc, raw, exists, err := LoadKotConfig(ds.KotConfigPath)
		writeJSON(w, http.StatusOK, map[string]any{
			"path":        ds.KotConfigPath,
			"exists":      exists,
			"config":      kc,
			"raw":         raw,
			"parse_error": errMsg(err),
		})
	case http.MethodPut:
		var body struct {
			Config  *KotConfig `json:"config"`
			Raw     string     `json:"raw"`
			Restart bool       `json:"restart"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		var kc KotConfig
		if body.Raw != "" {
			if err := yaml.Unmarshal([]byte(body.Raw), &kc); err != nil {
				writeErr(w, http.StatusBadRequest, "YAML 解析失败: "+err.Error())
				return
			}
		} else if body.Config != nil {
			kc = *body.Config
		} else {
			writeErr(w, http.StatusBadRequest, "缺少 config 或 raw")
			return
		}
		kc.Normalize()
		if err := kc.Validate(false); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		raw, err := s.saveAndMaybeReload(kc, body.Restart)
		// Clear stale ActiveNode if the pinned endpoint was removed/renamed via raw config edit.
		if s.Settings().ActiveNode != "" {
			found := false
			curActive := s.Settings().ActiveNode
			for _, ep := range kc.Endpoints {
				if strings.EqualFold(ep.Name, curActive) {
					found = true
					break
				}
			}
			if !found {
				ds := s.Settings()
				ds.ActiveNode = ""
				_ = SaveAppSettings(s.dataDir, ds)
				s.mu.Lock()
				s.settings.ActiveNode = ""
				s.mu.Unlock()
			}
		}
		restartErr := ""
		if err != nil {
			restartErr = err.Error()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"raw":           string(raw),
			"config":        kc,
			"restart_error": restartErr,
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *ControlServer) handleTunDetach(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.tunBridge != nil {
		s.tunBridge.Detach()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *ControlServer) handleElevate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if IsPrivileged() {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "already_privileged": true})
		return
	}
	if s.elevateFn == nil {
		writeErr(w, http.StatusBadRequest, "当前运行环境不支持一键提权")
		return
	}
	wasRunning := s.sup != nil && s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning
	launched, declined, err := s.elevateFn(wasRunning)
	if !launched {
		status := http.StatusInternalServerError
		if declined {
			status = http.StatusBadRequest
		}
		msg := "管理员授权失败"
		if err != nil {
			msg = err.Error()
		}
		writeErr(w, status, msg)
		return
	}
	s.logs.Add("kotctl", "已获取管理员授权，正在平滑移交至特权守护进程...")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "elevating": true})
	go func() {
		time.Sleep(180 * time.Millisecond)
		if s.stopFn != nil {
			s.stopFn()
		}
	}()
}

func normalizeLoopbackAddr(addr string) string {
	a := strings.TrimSpace(addr)
	if a == "" {
		return DefaultMixedListen
	}
	if strings.HasPrefix(a, "0.0.0.0:") {
		return "127.0.0.1:" + strings.TrimPrefix(a, "0.0.0.0:")
	}
	if strings.HasPrefix(a, "[::]:") {
		return "127.0.0.1:" + strings.TrimPrefix(a, "[::]:")
	}
	return a
}

// handleWaitReady actively probes connectivity through kot's live mixed inbound
// so Android only attaches VpnService / system proxy after the tunnel is really up.
func (s *ControlServer) handleWaitReady(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		TimeoutMs int `json:"timeout_ms"`
	}
	_ = decodeJSON(r, &body)
	timeout := time.Duration(body.TimeoutMs) * time.Millisecond
	if timeout < 2*time.Second || timeout > 30*time.Second {
		timeout = 12 * time.Second
	}

	ds := s.Settings()
	kc, _ := s.KotConfig()
	if s.sup.Status(ds.KotBinaryPath).State != StateRunning {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "kot 核心未运行"})
		return
	}
	if strings.EqualFold(strings.TrimSpace(kc.Routing.Mode), "direct") {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": "direct", "latency_ms": 1})
		return
	}

	mixedAddr := normalizeLoopbackAddr(s.sup.ActualMixedListen(kc.Mixed.Listen))
	providerAddr := s.sup.ActualProviderListen(kc.ClashProvider.Listen)
	var auth *proxy.Auth
	if kc.Mixed.Username != "" {
		auth = &proxy.Auth{User: kc.Mixed.Username, Password: kc.Mixed.Password}
	}
	testURL := strings.TrimSpace(ds.DelayTestURL)
	if testURL == "" {
		testURL = "http://cp.cloudflare.com/generate_204"
	}

	start := time.Now()
	deadline := start.Add(timeout)
	lastErr := "连接超时"
	for time.Now().Before(deadline) {
		if r.Context().Err() != nil {
			lastErr = "已取消"
			break
		}
		if s.sup.Status(ds.KotBinaryPath).State != StateRunning {
			lastErr = "kot 核心已退出"
			break
		}
		// Fast path: if kot already has a healthy active tunnel slot, succeed immediately.
		if tel := s.sup.FetchTelemetry(providerAddr); tel != nil {
			for _, ep := range tel.Endpoints {
				if ep.HealthySlots > 0 {
					writeJSON(w, http.StatusOK, map[string]any{
						"ok":         true,
						"transport":  ep.Transport,
						"endpoint":   ep.Name,
						"latency_ms": max(1, time.Since(start).Milliseconds()),
					})
					return
				}
			}
		}

		// Active probe: force kot to dial and establish a live tunnel session now.
		rem := time.Until(deadline)
		if rem > 6*time.Second {
			rem = 6 * time.Second
		}
		if rem < 500*time.Millisecond {
			rem = 500 * time.Millisecond
		}
		d, derr := proxy.SOCKS5("tcp", mixedAddr, auth, &net.Dialer{Timeout: rem})
		if derr != nil {
			lastErr = derr.Error()
			time.Sleep(350 * time.Millisecond)
			continue
		}
		pctx, cancel := context.WithTimeout(r.Context(), rem)
		tr := &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(cctx context.Context, network, addr string) (net.Conn, error) {
				if cd, ok := d.(proxy.ContextDialer); ok {
					return cd.DialContext(cctx, network, addr)
				}
				return d.Dial(network, addr)
			},
		}
		cli := &http.Client{
			Transport:     tr,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		}
		req, _ := http.NewRequestWithContext(pctx, http.MethodGet, testURL, nil)
		resp, err := cli.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			cancel()
			tr.CloseIdleConnections()
			if resp.StatusCode < 500 {
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":          true,
					"status_code": resp.StatusCode,
					"latency_ms":  max(1, time.Since(start).Milliseconds()),
				})
				return
			}
			lastErr = fmt.Sprintf("探测返回 HTTP %d", resp.StatusCode)
		} else {
			cancel()
			tr.CloseIdleConnections()
			lastErr = err.Error()
		}
		if time.Until(deadline) > 400*time.Millisecond {
			time.Sleep(350 * time.Millisecond)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         false,
		"error":      lastErr,
		"latency_ms": max(1, time.Since(start).Milliseconds()),
	})
}

func (s *ControlServer) handleActiveNode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	target := strings.TrimSpace(body.Name)
	kc, _ := s.KotConfig()
	ds := s.Settings()

	if target == "" {
		ds.ActiveNode = ""
		kc.Routing.Balancer = "auto"
	} else {
		foundIdx := -1
		for i, ep := range kc.Endpoints {
			if strings.EqualFold(ep.Name, target) {
				foundIdx = i
				break
			}
		}
		if foundIdx < 0 {
			writeErr(w, http.StatusNotFound, fmt.Sprintf("未找到节点 %q", target))
			return
		}
		selected := kc.Endpoints[foundIdx]
		if ds.DisabledNodes == nil {
			ds.DisabledNodes = map[string]bool{}
		}
		// Selecting a node automatically enables it.
		delete(ds.DisabledNodes, selected.Name)
		if foundIdx > 0 {
			reordered := make([]EndpointConfig, 0, len(kc.Endpoints))
			reordered = append(reordered, selected)
			reordered = append(reordered, kc.Endpoints[:foundIdx]...)
			reordered = append(reordered, kc.Endpoints[foundIdx+1:]...)
			kc.Endpoints = reordered
		}
		// Force fallback balancer so endpoints[0] is strictly preferred while keeping failover intact.
		kc.Routing.Balancer = "fallback"
		ds.ActiveNode = selected.Name
	}

	if err := SaveAppSettings(s.dataDir, ds); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.mu.Lock()
	s.settings = ds
	s.mu.Unlock()

	running := s.sup.Status(ds.KotBinaryPath).State == StateRunning
	if _, err := s.saveAndMaybeReload(kc, running && len(kc.Endpoints) > 0); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"active_node": ds.ActiveNode,
		"balancer":    kc.Routing.Balancer,
		"endpoints":   kc.Endpoints,
	})
}

func countEnabledNodes(eps []EndpointConfig, ds AppSettings) int {
	n := 0
	for _, ep := range eps {
		if ds.IsNodeEnabled(ep.Name) {
			n++
		}
	}
	return n
}

func (s *ControlServer) handleEndpointToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(body.Name)
	kc, _ := s.KotConfig()
	exists := false
	for _, ep := range kc.Endpoints {
		if ep.Name == name {
			exists = true
			break
		}
	}
	if !exists {
		writeErr(w, http.StatusNotFound, "endpoint not found")
		return
	}
	ds := s.Settings()
	if ds.DisabledNodes == nil {
		ds.DisabledNodes = map[string]bool{}
	}
	if body.Enabled {
		delete(ds.DisabledNodes, name)
	} else {
		ds.DisabledNodes[name] = true
		if strings.EqualFold(ds.ActiveNode, name) {
			ds.ActiveNode = ""
		}
	}
	if err := SaveAppSettings(s.dataDir, ds); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.mu.Lock()
	s.settings = ds
	s.mu.Unlock()
	if s.sup.Status(ds.KotBinaryPath).State == StateRunning && countEnabledNodes(kc.Endpoints, ds) > 0 {
		_ = s.sup.HotReload(ds)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"name":           name,
		"enabled":        body.Enabled,
		"disabled_nodes": ds.DisabledNodes,
	})
}

func (s *ControlServer) handleEndpoints(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Endpoint EndpointConfig `json:"endpoint"`
		Group    string         `json:"group"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	kc, _ := s.KotConfig()
	kc.Endpoints = append(kc.Endpoints, body.Endpoint)
	if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(body.Group) != "" {
		ds := s.Settings()
		ds.NodeGroups[body.Endpoint.Name] = strings.TrimSpace(body.Group)
		_ = SaveAppSettings(s.dataDir, ds)
		s.mu.Lock()
		s.settings = ds
		s.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "endpoints": kc.Endpoints})
}

func (s *ControlServer) handleEndpointItem(w http.ResponseWriter, r *http.Request) {
	idxStr := strings.TrimPrefix(r.URL.Path, "/api/endpoints/")
	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 {
		writeErr(w, http.StatusBadRequest, "invalid endpoint index")
		return
	}
	kc, _ := s.KotConfig()
	if idx >= len(kc.Endpoints) {
		writeErr(w, http.StatusNotFound, "endpoint not found")
		return
	}
	running := s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning
	switch r.Method {
	case http.MethodPut:
		var body struct {
			Endpoint EndpointConfig `json:"endpoint"`
			Group    string         `json:"group"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		oldName := kc.Endpoints[idx].Name
		kc.Endpoints[idx] = body.Endpoint
		if _, err := s.saveAndMaybeReload(kc, running); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		ds := s.Settings()
		if oldName != body.Endpoint.Name {
			delete(ds.NodeGroups, oldName)
			if ds.DisabledNodes != nil && ds.DisabledNodes[oldName] {
				delete(ds.DisabledNodes, oldName)
				ds.DisabledNodes[body.Endpoint.Name] = true
			}
			if strings.EqualFold(ds.ActiveNode, oldName) {
				ds.ActiveNode = body.Endpoint.Name
			}
		}
		if strings.TrimSpace(body.Group) != "" {
			ds.NodeGroups[body.Endpoint.Name] = strings.TrimSpace(body.Group)
		} else {
			delete(ds.NodeGroups, body.Endpoint.Name)
		}
		_ = SaveAppSettings(s.dataDir, ds)
		s.mu.Lock()
		s.settings = ds
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "endpoints": kc.Endpoints})
	case http.MethodDelete:
		removed := kc.Endpoints[idx].Name
		kc.Endpoints = append(kc.Endpoints[:idx], kc.Endpoints[idx+1:]...)
		ds := s.Settings()
		if strings.EqualFold(ds.ActiveNode, removed) {
			ds.ActiveNode = ""
			kc.Routing.Balancer = "auto"
		}
		if _, err := s.saveAndMaybeReload(kc, running && len(kc.Endpoints) > 0); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		delete(ds.NodeGroups, removed)
		if ds.DisabledNodes != nil {
			delete(ds.DisabledNodes, removed)
		}
		_ = SaveAppSettings(s.dataDir, ds)
		s.mu.Lock()
		s.settings = ds
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "endpoints": kc.Endpoints})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *ControlServer) handleURIImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		URIs string `json:"uris"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	kc, _ := s.KotConfig()
	existing := make(map[string]bool, len(kc.Endpoints))
	for _, ep := range kc.Endpoints {
		existing[ep.Name] = true
	}
	added := 0
	cfOverrides := make([]CFOverride, 0)
	var errs []string
	for _, line := range strings.Split(body.URIs, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "kot-cf://") {
			ov, err := ParseKotCFURI(line)
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			cfOverrides = append(cfOverrides, ov)
			continue
		}
		ep, err := ParseKotURI(line)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		base := ep.Name
		for n := 2; existing[ep.Name]; n++ {
			ep.Name = fmt.Sprintf("%s-%d", base, n)
		}
		existing[ep.Name] = true
		// If global PSK is empty and imported node has one, keep it on the node.
		kc.Endpoints = append(kc.Endpoints, ep)
		added++
	}
	if len(cfOverrides) > 0 {
		ApplyCFOverridesToXHTTP(&kc.XHTTP, cfOverrides, false, nil)
	}
	if added == 0 && len(cfOverrides) == 0 {
		msg := "未解析到有效 kot:// 或 kot-cf:// 链接"
		if len(errs) > 0 {
			msg += ": " + errs[0]
		}
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "added": added, "cf_added": len(cfOverrides), "errors": errs})
}

func (s *ControlServer) handleCFImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Text          string   `json:"text"`
		Replace       bool     `json:"replace"`
		EndpointIndex *int     `json:"endpoint_index"`
		PreferredIPs  []string `json:"preferred_ips"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var overrides []CFOverride
	var errs []string
	for _, line := range strings.Split(body.Text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ov, err := ParseKotCFURI(line)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		overrides = append(overrides, ov)
	}
	if len(overrides) == 0 {
		msg := "未解析到有效 kot-cf:// 链接"
		if len(errs) > 0 {
			msg += ": " + errs[0]
		}
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	kc, _ := s.KotConfig()
	if body.EndpointIndex != nil && *body.EndpointIndex >= 0 {
		idx := *body.EndpointIndex
		if idx >= len(kc.Endpoints) {
			writeErr(w, http.StatusNotFound, "endpoint not found")
			return
		}
		if kc.Endpoints[idx].XHTTP == nil {
			kc.Endpoints[idx].XHTTP = &XHTTPTransportConf{}
		}
		ApplyCFOverridesToXHTTP(kc.Endpoints[idx].XHTTP, overrides, body.Replace, body.PreferredIPs)
	} else {
		ApplyCFOverridesToXHTTP(&kc.XHTTP, overrides, body.Replace, body.PreferredIPs)
	}
	if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"added":   len(overrides),
		"errors":  errs,
		"domains": len(kc.XHTTP.CFDynamic.ResolvedDomains()),
	})
}

func (s *ControlServer) handleCFExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	kc, _ := s.KotConfig()
	xhttpCfg := kc.XHTTP
	labelPrefix := ""
	if idxStr := strings.TrimSpace(r.URL.Query().Get("index")); idxStr != "" {
		idx, err := strconv.Atoi(idxStr)
		if err != nil || idx < 0 || idx >= len(kc.Endpoints) {
			writeErr(w, http.StatusBadRequest, "invalid endpoint index")
			return
		}
		if kc.Endpoints[idx].XHTTP != nil {
			xhttpCfg = *kc.Endpoints[idx].XHTTP
		} else {
			xhttpCfg = XHTTPTransportConf{}
		}
		labelPrefix = kc.Endpoints[idx].Name
	}
	resolved := xhttpCfg.CFDynamic.ResolvedDomains()
	if len(resolved) == 0 {
		writeErr(w, http.StatusNotFound, "当前未配置 Cloudflare 泛域名")
		return
	}
	uris := make([]string, 0, len(resolved))
	for _, d := range resolved {
		ov := CFOverride{
			Name:               labelPrefix,
			Domain:             d.Domain,
			AuthToken:          d.AuthToken,
			AuthHeader:         d.AuthHeader,
			HostFormat:         d.HostFormat,
			OriginPort:         d.OriginPort,
			Path:               xhttpCfg.Path,
			PreferredIPs:       d.PreferredIPs,
			AutoSelectIP:       d.AutoSelectIP,
			InsecureSkipVerify: xhttpCfg.InsecureSkipVerify,
		}
		if xhttpCfg.PlainHTTP {
			t := true
			ov.PlainHTTP = &t
		}
		uris = append(uris, FormatKotCFURI(ov))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"uris": uris,
		"text": strings.Join(uris, "\n"),
	})
}

func (s *ControlServer) handleURIExport(w http.ResponseWriter, r *http.Request) {
	idxStr := strings.TrimPrefix(r.URL.Path, "/api/uri/export/")
	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 {
		writeErr(w, http.StatusBadRequest, "invalid index")
		return
	}
	kc, _ := s.KotConfig()
	if idx >= len(kc.Endpoints) {
		writeErr(w, http.StatusNotFound, "endpoint not found")
		return
	}
	raw, err := FormatKotURI(kc.Endpoints[idx], kc)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"uri": raw})
}

func (s *ControlServer) handleGenerate(w http.ResponseWriter, _ *http.Request) {
	uuid, _ := GenerateUUID()
	psk, _ := GenerateHex(24)
	writeJSON(w, http.StatusOK, map[string]string{"uuid": uuid, "psk": psk})
}

func (s *ControlServer) handleInterfaces(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"interfaces": ListNetworkInterfaces()})
}

type kotDelayProbeResp struct {
	OK         bool   `json:"ok"`
	Name       string `json:"name"`
	Delay      int64  `json:"delay"`
	LatencyMs  int64  `json:"latency_ms"`
	StatusCode int    `json:"status_code,omitempty"`
	Transport  string `json:"transport,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (s *ControlServer) delayTestURL() string {
	u := strings.TrimSpace(s.Settings().DelayTestURL)
	if u == "" {
		return "http://cp.cloudflare.com/generate_204"
	}
	return u
}

// probeViaRunningKotDelay executes a Clash-Verge-style real HTTP URLTest via
// the running kot core's /delay endpoint (through that node's live tunnel).
func probeViaRunningKotDelay(ctx context.Context, providerAddr, epName, testURL string, timeout time.Duration) (PingResult, bool) {
	res := PingResult{Name: epName, CheckedAt: time.Now().Format(time.RFC3339)}
	addr := normalizeLoopbackAddr(providerAddr)
	if addr == "" {
		return res, false
	}
	q := url.Values{}
	q.Set("name", epName)
	q.Set("url", testURL)
	q.Set("timeout", strconv.Itoa(int(timeout.Milliseconds())))
	reqURL := fmt.Sprintf("http://%s/delay?%s", addr, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return res, false
	}
	cli := &http.Client{
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
		Timeout:   timeout + 2*time.Second,
	}
	resp, err := cli.Do(req)
	if err != nil {
		return res, false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// Older kot binary without /delay support.
		return res, false
	}
	if resp.StatusCode != http.StatusOK {
		return res, false
	}
	var payload kotDelayProbeResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16*1024)).Decode(&payload); err != nil {
		return res, false
	}
	if strings.Contains(strings.ToLower(payload.Error), "not found in running kot") {
		return res, false
	}
	ms := payload.LatencyMs
	if ms == 0 {
		ms = payload.Delay
	}
	res.OK = payload.OK
	res.LatencyMs = ms
	res.StatusCode = payload.StatusCode
	res.Error = payload.Error
	if payload.Transport != "" {
		res.Method = "http:" + payload.Transport
	} else {
		res.Method = "http-urltest"
	}
	return res, true
}

// probeViaKotCLI executes a one-shot `kot probe` subprocess that establishes
// real kot proxy tunnels and performs real HTTP GET URLTests for one or more
// endpoints (used for disabled nodes or when the kot core is stopped).
func (s *ControlServer) probeViaKotCLI(ctx context.Context, eps []EndpointConfig, kc KotConfig, testURL string, timeout time.Duration) map[string]PingResult {
	out := make(map[string]PingResult, len(eps))
	if len(eps) == 0 {
		return out
	}
	now := time.Now().Format(time.RFC3339)
	failAll := func(msg string) map[string]PingResult {
		for _, ep := range eps {
			out[ep.Name] = PingResult{Name: ep.Name, OK: false, Method: "http-urltest", Error: msg, CheckedAt: now}
		}
		return out
	}

	bin, _ := s.sup.FindBinary(s.Settings().KotBinaryPath)
	if bin == "" {
		return failAll("未找到 kot 核心二进制")
	}

	// Build minimal temporary client YAML containing only the requested endpoints.
	probeCfg := kc
	probeCfg.Mode = "client"
	probeCfg.Mixed = MixedConfig{}
	probeCfg.SysProxy = SysProxyConfig{}
	probeCfg.TUN = TUNConfig{}
	probeCfg.TProxy = TProxyConfig{}
	probeCfg.DNS = DNSConfig{}
	probeCfg.ClashProvider = ClashProviderConfig{}
	probeCfg.Endpoints = make([]EndpointConfig, len(eps))
	for i, ep := range eps {
		cp := ep
		cp.HTTP = nil
		cp.SOCKS5 = nil
		cp.VLESS = nil
		cp.Forward = nil
		probeCfg.Endpoints[i] = cp
	}

	tmpFile, err := os.CreateTemp(s.dataDir, "kot-probe-*.yaml")
	if err != nil {
		return failAll("创建测速配置失败: " + err.Error())
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	if _, err := SaveKotConfig(tmpPath, probeCfg); err != nil {
		return failAll("写入测速配置失败: " + err.Error())
	}

	pctx, cancel := context.WithTimeout(ctx, timeout+4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin, "probe",
		"-c", tmpPath,
		"--url", testURL,
		"--timeout", timeout.String(),
	)
	HideCmdWindow(cmd)
	rawOut, err := cmd.Output()
	if err != nil {
		errText := err.Error()
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			errText = strings.TrimSpace(string(ee.Stderr))
		}
		return failAll("代理测速失败: " + errText)
	}

	var parsed []kotDelayProbeResp
	if err := json.Unmarshal(rawOut, &parsed); err != nil {
		return failAll("解析测速结果失败: " + err.Error())
	}
	for _, r := range parsed {
		ms := r.LatencyMs
		if ms == 0 {
			ms = r.Delay
		}
		method := "http-urltest"
		if r.Transport != "" {
			method = "http:" + r.Transport
		}
		out[r.Name] = PingResult{
			Name:       r.Name,
			OK:         r.OK,
			LatencyMs:  ms,
			Method:     method,
			StatusCode: r.StatusCode,
			Error:      r.Error,
			CheckedAt:  now,
		}
	}
	for _, ep := range eps {
		if _, ok := out[ep.Name]; !ok {
			out[ep.Name] = PingResult{Name: ep.Name, OK: false, Method: "http-urltest", Error: "未返回测速结果", CheckedAt: now}
		}
	}
	return out
}

func (s *ControlServer) pingEndpoint(ctx context.Context, ep EndpointConfig, kc KotConfig) PingResult {
	const probeTimeout = 8 * time.Second
	pctx, cancel := context.WithTimeout(ctx, probeTimeout+2*time.Second)
	defer cancel()
	testURL := s.delayTestURL()

	// 1. Clash-Verge-style real HTTP URLTest via running kot core's /delay API.
	if s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning {
		providerAddr := s.sup.ActualProviderListen(kc.ClashProvider.Listen)
		if res, handled := probeViaRunningKotDelay(pctx, providerAddr, ep.Name, testURL, probeTimeout); handled {
			s.setLatency(res)
			return res
		}
	}

	// 2. If this endpoint exposes a dedicated local HTTP/SOCKS5 inbound while running, probe through it.
	if s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning {
		if ep.HTTP != nil && ep.HTTP.Listen != "" {
			res := PingResult{Name: ep.Name, CheckedAt: time.Now().Format(time.RFC3339)}
			u := &url.URL{Scheme: "http", Host: ep.HTTP.Listen}
			if ep.HTTP.Username != "" {
				u.User = url.UserPassword(ep.HTTP.Username, ep.HTTP.Password)
			}
			tr := &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}
			defer tr.CloseIdleConnections()
			cli := &http.Client{Transport: tr, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
			req, _ := http.NewRequestWithContext(pctx, http.MethodGet, testURL, nil)
			start := time.Now()
			resp, err := cli.Do(req)
			res.LatencyMs = max(1, time.Since(start).Milliseconds())
			res.Method = "http-proxy"
			if err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
				_ = resp.Body.Close()
				res.StatusCode = resp.StatusCode
				res.OK = resp.StatusCode < 500
				if !res.OK {
					res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
				}
				s.setLatency(res)
				return res
			}
		}
		if ep.SOCKS5 != nil && ep.SOCKS5.Listen != "" {
			res := PingResult{Name: ep.Name, CheckedAt: time.Now().Format(time.RFC3339)}
			var auth *proxy.Auth
			if ep.SOCKS5.Username != "" {
				auth = &proxy.Auth{User: ep.SOCKS5.Username, Password: ep.SOCKS5.Password}
			}
			d, derr := proxy.SOCKS5("tcp", ep.SOCKS5.Listen, auth, proxy.Direct)
			if derr == nil {
				tr := &http.Transport{
					DisableKeepAlives: true,
					DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
						return d.Dial(network, addr)
					},
				}
				defer tr.CloseIdleConnections()
				cli := &http.Client{Transport: tr, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
				req, _ := http.NewRequestWithContext(pctx, http.MethodGet, testURL, nil)
				start := time.Now()
				resp, err := cli.Do(req)
				res.LatencyMs = max(1, time.Since(start).Milliseconds())
				res.Method = "socks5-proxy"
				if err == nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
					_ = resp.Body.Close()
					res.StatusCode = resp.StatusCode
					res.OK = resp.StatusCode < 500
					s.setLatency(res)
					return res
				}
			}
		}
	}

	// 3. Disabled node or core stopped: run real HTTP URLTest via one-shot `kot probe`.
	batch := s.probeViaKotCLI(pctx, []EndpointConfig{ep}, kc, testURL, probeTimeout)
	res := batch[ep.Name]
	s.setLatency(res)
	return res
}

func (s *ControlServer) setLatency(r PingResult) {
	s.mu.Lock()
	s.latencies[r.Name] = r
	s.mu.Unlock()
}

func (s *ControlServer) handlePing(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Index int `json:"index"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	kc, _ := s.KotConfig()
	if body.Index < 0 || body.Index >= len(kc.Endpoints) {
		writeErr(w, http.StatusNotFound, "endpoint not found")
		return
	}
	writeJSON(w, http.StatusOK, s.pingEndpoint(r.Context(), kc.Endpoints[body.Index], kc))
}

func (s *ControlServer) handlePingAll(w http.ResponseWriter, r *http.Request) {
	const probeTimeout = 8 * time.Second
	kc, _ := s.KotConfig()
	results := make([]PingResult, len(kc.Endpoints))
	if len(kc.Endpoints) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
		return
	}

	testURL := s.delayTestURL()
	ds := s.Settings()
	running := s.sup.Status(ds.KotBinaryPath).State == StateRunning
	providerAddr := s.sup.ActualProviderListen(kc.ClashProvider.Listen)

	liveSet := make(map[string]bool)
	if running {
		if tel := s.sup.FetchTelemetry(providerAddr); tel != nil {
			for _, est := range tel.Endpoints {
				liveSet[est.Name] = true
			}
		} else {
			activeEps, _ := selectRuntimeEndpoints(kc, ds)
			for _, ep := range activeEps {
				liveSet[ep.Name] = true
			}
		}
	}

	var liveIdxs []int
	var offlineIdxs []int
	var offlineEps []EndpointConfig
	for i, ep := range kc.Endpoints {
		if running && liveSet[ep.Name] {
			liveIdxs = append(liveIdxs, i)
		} else {
			offlineIdxs = append(offlineIdxs, i)
			offlineEps = append(offlineEps, ep)
		}
	}

	var wg sync.WaitGroup
	// Run live endpoints concurrently through running kot /delay API.
	if len(liveIdxs) > 0 {
		sem := make(chan struct{}, 6)
		for _, idx := range liveIdxs {
			wg.Add(1)
			go func(i int, ep EndpointConfig) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				pctx, cancel := context.WithTimeout(r.Context(), probeTimeout+2*time.Second)
				defer cancel()
				if res, handled := probeViaRunningKotDelay(pctx, providerAddr, ep.Name, testURL, probeTimeout); handled {
					s.setLatency(res)
					results[i] = res
					return
				}
				results[i] = s.pingEndpoint(r.Context(), ep, kc)
			}(idx, kc.Endpoints[idx])
		}
	}

	// Run all disabled/offline endpoints in a single parallel `kot probe` invocation.
	if len(offlineEps) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			batch := s.probeViaKotCLI(r.Context(), offlineEps, kc, testURL, probeTimeout)
			for _, idx := range offlineIdxs {
				ep := kc.Endpoints[idx]
				res := batch[ep.Name]
				s.setLatency(res)
				results[idx] = res
			}
		}()
	}

	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func mapClashAction(raw string, endpointNames map[string]string, fallback string) string {
	s := strings.TrimSpace(raw)
	up := strings.ToUpper(s)
	switch {
	case up == "DIRECT" || strings.Contains(s, "直连") || strings.Contains(up, "LOCAL"):
		return "DIRECT"
	case up == "REJECT" || up == "REJECT-DROP" || up == "BLOCK" || strings.Contains(s, "广告") || strings.Contains(s, "拦截"):
		return "BLOCK"
	case up == "PROXY":
		return "PROXY"
	case strings.HasPrefix(up, "PROXY:"):
		return "PROXY:" + strings.TrimSpace(s[6:])
	}
	if realName, ok := endpointNames[strings.ToLower(s)]; ok {
		return "PROXY:" + realName
	}
	if fallback == "DIRECT" || fallback == "BLOCK" || fallback == "PROXY" {
		return fallback
	}
	return "PROXY"
}

func parseClashRuleLines(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	// Try full Clash YAML profile (`rules: [...]`) or rule-provider (`payload: [...]`).
	var doc struct {
		Rules   []string `yaml:"rules"`
		Payload []string `yaml:"payload"`
	}
	if strings.Contains(trimmed, "rules:") || strings.Contains(trimmed, "payload:") {
		if err := yaml.Unmarshal([]byte(trimmed), &doc); err == nil {
			if len(doc.Rules) > 0 {
				return doc.Rules
			}
			if len(doc.Payload) > 0 {
				return doc.Payload
			}
		}
	}
	// Fallback: parse raw lines / YAML bullet list items.
	var out []string
	for _, line := range strings.Split(trimmed, "\n") {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "#") || l == "rules:" || l == "payload:" {
			continue
		}
		if strings.HasPrefix(l, "- ") {
			l = strings.TrimSpace(strings.TrimPrefix(l, "- "))
		}
		l = strings.Trim(l, `"'`)
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (s *ControlServer) handleImportClashRules(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		URL              string `json:"url"`
		Text             string `json:"text"`
		Mode             string `json:"mode"`   // append | replace
		Target           string `json:"target"` // auto | rules | ruleset
		Tag              string `json:"tag"`
		DefaultAction    string `json:"default_action"`
		SaveSubscription bool   `json:"save_subscription"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	sourceURL := strings.TrimSpace(body.URL)
	usedURL := ""
	rawText := body.Text
	if strings.TrimSpace(rawText) == "" && sourceURL != "" {
		proxyAddr := ""
		if s.sup != nil && s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning {
			curCfg, _ := s.KotConfig()
			proxyAddr = s.sup.ActualMixedListen(curCfg.Mixed.Listen)
			if host, port, err := net.SplitHostPort(proxyAddr); err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
				proxyAddr = net.JoinHostPort("127.0.0.1", port)
			}
		}
		data, actual, err := fetchRemoteRulesWithProxy(r.Context(), sourceURL, proxyAddr)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		rawText = string(data)
		usedURL = actual
		if normPrimary, _, err := normalizeRuleURL(sourceURL); err == nil {
			sourceURL = normPrimary
		}
	}

	lines, kind := parseClashDocument(rawText)
	if len(lines) == 0 {
		writeErr(w, http.StatusBadRequest, "未解析到任何 Clash 规则行")
		return
	}
	kc, _ := s.KotConfig()
	epNames := make(map[string]string, len(kc.Endpoints))
	for _, ep := range kc.Endpoints {
		epNames[strings.ToLower(ep.Name)] = ep.Name
	}
	fallback := normalizeRoutingAction(body.DefaultAction)

	targetMode := strings.ToLower(strings.TrimSpace(body.Target))
	if targetMode == "" {
		targetMode = "auto"
	}

	useRuleSet := targetMode == "ruleset" || (targetMode == "auto" && (kind == "payload" || len(lines) > 500))
	if useRuleSet {
		baseTag := sanitizeRuleTag(body.Tag)
		if strings.TrimSpace(body.Tag) == "" {
			if sourceURL != "" {
				baseTag = inferTagFromURL(sourceURL)
			} else {
				baseTag = "imported-clash"
			}
		}

		// Handle mixed-action `rules:` YAML by splitting into per-action rule_set files.
		if kind == "rules" {
			buckets, skipped := splitMixedRulesByAction(lines, epNames, fallback)
			totalAdded := 0
			createdTags := []string{}
			now := time.Now().Format("2006-01-02 15:04:05")
			for _, act := range []string{"BLOCK", "DIRECT", "PROXY"} {
				entries := buckets[act]
				if len(entries) == 0 {
					continue
				}
				compiled, count, sk := compileRuleSetEntries(entries)
				skipped += sk
				if count == 0 {
					continue
				}
				bTag := formatRuleBucketName(baseTag, act)
				p, err := writeCompiledRuleSet(s.dataDir, bTag, compiled)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, err.Error())
					return
				}
				kc.Routing.RuleSets = upsertRuleSetConfig(kc.Routing.RuleSets, RuleSetConfig{
					Tag:    bTag,
					Path:   p,
					Action: act,
				})
				createdTags = append(createdTags, bTag)
				totalAdded += count
				if body.SaveSubscription && sourceURL != "" && act == fallback {
					s.upsertRuleSubscription(RuleSubscription{
						Tag:         bTag,
						Name:        bTag,
						URL:         sourceURL,
						Action:      act,
						Enabled:     true,
						EntryCount:  count,
						LastUpdated: now,
					})
				}
			}
			if totalAdded == 0 {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("未找到 kot 支持的规则（已跳过 %d 条不兼容规则）", skipped))
				return
			}
			if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":              true,
				"mode":            "ruleset",
				"tags":            createdTags,
				"source_url":      usedURL,
				"added":           totalAdded,
				"skipped":         skipped,
				"active_rulesets": len(kc.Routing.RuleSets),
			})
			return
		}

		// Standard rule-provider (`payload:` or plain list) -> single compiled .list file.
		compiled, count, skipped := compileRuleSetEntries(lines)
		if count == 0 {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("未解析到有效域名或 CIDR 规则（已跳过 %d 条）", skipped))
			return
		}
		p, err := writeCompiledRuleSet(s.dataDir, baseTag, compiled)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		now := time.Now().Format("2006-01-02 15:04:05")
		if body.SaveSubscription && sourceURL != "" {
			s.upsertRuleSubscription(RuleSubscription{
				Tag:         baseTag,
				Name:        baseTag,
				URL:         sourceURL,
				Action:      fallback,
				Enabled:     true,
				EntryCount:  count,
				LastUpdated: now,
			})
			s.syncRuleSetsFromSubscriptions(&kc, s.Settings().RuleSubscriptions)
		} else {
			kc.Routing.RuleSets = upsertRuleSetConfig(kc.Routing.RuleSets, RuleSetConfig{
				Tag:    baseTag,
				Path:   p,
				Action: fallback,
			})
		}
		if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"mode":            "ruleset",
			"tag":             baseTag,
			"source_url":      usedURL,
			"added":           count,
			"skipped":         skipped,
			"active_rulesets": len(kc.Routing.RuleSets),
		})
		return
	}

	var converted []string
	var directDomainAdded int
	skipped := 0
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		// Rule-provider shorthand: plain domain suffix like "+.example.com" or "example.com"
		if !strings.Contains(l, ",") {
			d := strings.TrimPrefix(strings.TrimPrefix(l, "+."), ".")
			if strings.Contains(d, ".") && !strings.ContainsAny(d, " /\\") {
				converted = append(converted, fmt.Sprintf("DOMAIN-SUFFIX,%s,%s", strings.ToLower(d), fallback))
			} else {
				skipped++
			}
			continue
		}
		parts := strings.Split(l, ",")
		typ := strings.ToUpper(strings.TrimSpace(parts[0]))
		if typ == "MATCH" && len(parts) >= 2 {
			act := mapClashAction(parts[1], epNames, fallback)
			converted = append(converted, fmt.Sprintf("MATCH,%s", act))
			continue
		}
		if len(parts) < 3 {
			skipped++
			continue
		}
		val := strings.TrimSpace(parts[1])
		act := mapClashAction(parts[2], epNames, fallback)
		switch typ {
		case "DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD":
			converted = append(converted, fmt.Sprintf("%s,%s,%s", typ, strings.ToLower(val), act))
		case "IP-CIDR", "IP-CIDR6":
			if _, _, err := net.ParseCIDR(val); err != nil {
				skipped++
				continue
			}
			converted = append(converted, fmt.Sprintf("%s,%s,%s", typ, val, act))
		case "DST-PORT":
			if !validPortString(val) {
				skipped++
				continue
			}
			converted = append(converted, fmt.Sprintf("DST-PORT,%s,%s", val, act))
		case "GEOSITE":
			if strings.EqualFold(val, "cn") && act == "DIRECT" {
				if !sliceContainsFold(kc.Routing.DirectDomains, "cn") {
					kc.Routing.DirectDomains = append(kc.Routing.DirectDomains, "cn")
					directDomainAdded++
				}
			} else {
				skipped++
			}
		default:
			// Unsupported Clash types (e.g. PROCESS-NAME, RULE-SET, GEOIP) are safely skipped.
			skipped++
		}
	}

	if len(converted) == 0 && directDomainAdded == 0 {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("未找到 kot 支持的规则（已跳过 %d 条不兼容规则，支持 DOMAIN/DOMAIN-SUFFIX/DOMAIN-KEYWORD/IP-CIDR/IP-CIDR6/DST-PORT/MATCH）", skipped))
		return
	}

	var next []string
	if strings.EqualFold(body.Mode, "replace") {
		next = []string{}
	} else {
		next = append([]string(nil), kc.Routing.Rules...)
	}
	seen := make(map[string]bool, len(next)+len(converted))
	for _, existing := range next {
		seen[strings.ToLower(strings.TrimSpace(existing))] = true
	}
	added := 0
	for _, rule := range converted {
		key := strings.ToLower(rule)
		if seen[key] {
			continue
		}
		seen[key] = true
		next = append(next, rule)
		added++
	}
	kc.Routing.Rules = next
	if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"mode":                "rules",
		"source_url":          usedURL,
		"added":               added,
		"skipped":             skipped,
		"direct_domain_added": directDomainAdded,
		"total_rules":         len(kc.Routing.Rules),
		"rules":               kc.Routing.Rules,
	})
}

func upsertRuleSetConfig(list []RuleSetConfig, item RuleSetConfig) []RuleSetConfig {
	for i := range list {
		if strings.EqualFold(list[i].Tag, item.Tag) || list[i].Path == item.Path {
			list[i] = item
			return list
		}
	}
	return append(list, item)
}

func sliceContainsFold(list []string, target string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), target) {
			return true
		}
	}
	return false
}

type CFProbeResult struct {
	Target    string `json:"target"`
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

func (s *ControlServer) handleCFProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Targets []string `json:"targets"`
		SNI     string   `json:"sni"`
	}
	_ = decodeJSON(r, &body)
	kc, _ := s.KotConfig()
	targets := normalizePreferredIPList(body.Targets)
	if len(targets) == 0 {
		targets = normalizePreferredIPList(kc.XHTTP.CFDynamic.PreferredIPs)
	}
	if len(targets) == 0 {
		writeErr(w, http.StatusBadRequest, "请先填写至少一个优选 CF 域名或 IP")
		return
	}
	sni := strings.TrimSpace(body.SNI)
	if sni == "" {
		if ds := kc.XHTTP.CFDynamic.ResolvedDomains(); len(ds) > 0 {
			sni = "probe." + ds[0].Domain
		}
	}
	results := make([]CFProbeResult, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, raw := range targets {
		wg.Add(1)
		go func(idx int, entry string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res := CFProbeResult{Target: entry}
			host, port, ip, err := ParseServerHost(entry)
			if err != nil {
				res.Error = err.Error()
				results[idx] = res
				return
			}
			dialHost := host
			if ip.IsValid() {
				dialHost = ip.String()
			}
			tgt := net.JoinHostPort(dialHost, strconv.Itoa(int(port)))
			probeSNI := sni
			if probeSNI == "" && !ip.IsValid() {
				probeSNI = host
			}
			d := &net.Dialer{Timeout: 3 * time.Second}
			tlsCfg := &tls.Config{ServerName: probeSNI, InsecureSkipVerify: true}
			start := time.Now()
			conn, derr := tls.DialWithDialer(d, "tcp", tgt, tlsCfg)
			res.LatencyMs = max(1, time.Since(start).Milliseconds())
			if derr != nil {
				res.Error = derr.Error()
				results[idx] = res
				return
			}
			_ = conn.Close()
			res.OK = true
			results[idx] = res
		}(i, raw)
	}
	wg.Wait()
	sort.Slice(results, func(i, j int) bool {
		if results[i].OK != results[j].OK {
			return results[i].OK
		}
		return results[i].LatencyMs < results[j].LatencyMs
	})
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *ControlServer) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "updater not initialized")
		return
	}
	writeJSON(w, http.StatusOK, s.updater.Status())
}

func (s *ControlServer) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "updater not initialized")
		return
	}
	var body struct {
		IncludePrerelease *bool `json:"include_prerelease,omitempty"`
	}
	_ = decodeJSON(r, &body)
	snap, err := s.updater.Check(r.Context(), body.IncludePrerelease)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"status": snap,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": snap,
	})
}

func (s *ControlServer) handleUpdateDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "updater not initialized")
		return
	}
	var body struct {
		Target string `json:"target"` // client | core
		Async  bool   `json:"async"`
	}
	_ = decodeJSON(r, &body)
	target := strings.ToLower(strings.TrimSpace(body.Target))
	if target != "core" {
		target = "client"
	}
	if body.Async {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			_, _ = s.updater.Download(ctx, target, false)
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":     true,
			"status": s.updater.Status(),
		})
		return
	}
	snap, err := s.updater.Download(r.Context(), target, false)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"status": snap,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": snap,
	})
}

func (s *ControlServer) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.updater == nil {
		writeErr(w, http.StatusServiceUnavailable, "updater not initialized")
		return
	}
	var body struct {
		Target string `json:"target"` // client | core
	}
	_ = decodeJSON(r, &body)
	target := strings.ToLower(strings.TrimSpace(body.Target))
	if target != "core" {
		target = "client"
	}
	res, err := s.updater.Apply(r.Context(), target)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"status": s.updater.Status(),
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *ControlServer) handleUpdateIgnore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ds := s.Settings()
	ds.IgnoredVersion = strings.TrimSpace(body.Version)
	if err := s.SaveSettingsDirect(ds); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.updater != nil {
		s.updater.mu.Lock()
		if s.updater.snap.Client != nil {
			s.updater.snap.Client.Ignored = ds.IgnoredVersion != "" && strings.EqualFold(ds.IgnoredVersion, s.updater.snap.Client.LatestVersion)
			if s.updater.snap.Client.Ignored {
				s.updater.snap.AutoApplyReady = false
			}
		}
		s.updater.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"ignored_version": ds.IgnoredVersion,
	})
}

func errMsg(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
