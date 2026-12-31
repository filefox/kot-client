package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestKotURIRoundTrip(t *testing.T) {
	global := DefaultKotConfig()
	raw := "kot://mysecretpsk@node.example.com:443?tx=auto&ports=40443,40444&sni=www.cloudflare.com&fp=firefox&bw=300&max_bw=1000&stripe=4#jp-tokyo"
	ep, err := ParseKotURI(raw)
	if err != nil {
		t.Fatalf("ParseKotURI failed: %v", err)
	}
	if ep.Name != "jp-tokyo" || ep.ServerAddr != "node.example.com:443" || ep.PSK != "mysecretpsk" {
		t.Fatalf("unexpected parsed endpoint: %+v", ep)
	}
	if ep.TLS == nil || ep.TLS.SNI != "www.cloudflare.com" || ep.TLS.Fingerprint != "firefox" {
		t.Fatalf("unexpected TLS config: %+v", ep.TLS)
	}
	if ep.KCP == nil || ep.KCP.BandwidthMbps != 300 || ep.KCP.MaxBandwidthMbps != 1000 {
		t.Fatalf("unexpected KCP config: %+v", ep.KCP)
	}
	if ep.StripeConns == nil || *ep.StripeConns != 4 {
		t.Fatalf("unexpected stripe_conns: %v", ep.StripeConns)
	}

	exported, err := FormatKotURI(ep, global)
	if err != nil {
		t.Fatalf("FormatKotURI failed: %v", err)
	}
	reparsed, err := ParseKotURI(exported)
	if err != nil {
		t.Fatalf("re-parse failed: %v", err)
	}
	if reparsed.Name != ep.Name || reparsed.ServerAddr != ep.ServerAddr || reparsed.PSK != ep.PSK {
		t.Fatalf("round-trip mismatch: %+v vs %+v", reparsed, ep)
	}
}

func TestConfigValidationV3(t *testing.T) {
	cfg := DefaultKotConfig()
	cfg.PSK = "secret"
	cfg.Endpoints = []EndpointConfig{
		{
			Name:        "jp-1",
			ServerAddr:  "203.0.113.10:443",
			ServerPorts: []string{"40443", "41000-41010"},
			Transport:   "auto",
		},
	}
	cfg.Normalize()
	if err := cfg.Validate(true); err != nil {
		t.Fatalf("expected valid config, got: %v", err)
	}

	cfg.Transport = "invalid-tx"
	if err := cfg.Validate(true); err == nil {
		t.Fatalf("expected invalid transport error")
	}
}

func TestControlServerURIImportAndStatus(t *testing.T) {
	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer failed: %v", err)
	}
	h := srv.routes()

	body, _ := json.Marshal(map[string]string{
		"uris": "kot://testpsk@example.com:443?ports=40443#node-a",
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/uri/import", bytes.NewReader(body))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed (%d): %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("status failed (%d): %s", rec2.Code, rec2.Body.String())
	}
	var st map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status failed: %v", err)
	}
	eps, ok := st["endpoints"].([]any)
	if !ok || len(eps) != 1 {
		t.Fatalf("expected 1 endpoint in status, got: %v", st["endpoints"])
	}
}

func TestVersionComparison(t *testing.T) {
	if tag := ExtractVersionTag("kot v3.0.0 (commit abc123)"); tag != "v3.0.0" {
		t.Fatalf("unexpected tag: %q", tag)
	}
	if !IsOlderVersion("v2.1.2", "v3.0.0") {
		t.Fatalf("expected v2.1.2 < v3.0.0")
	}
	if IsOlderVersion("v3.0.0", "v3.0.0") {
		t.Fatalf("expected v3.0.0 == v3.0.0")
	}
}

func TestCFDynamicSchemaAndMultiDomain(t *testing.T) {
	rawYAML := `
mode: client
psk: "secret-psk"
transport: auto
xhttp:
  path: "/assets/sync"
  cf_dynamic:
    enabled: true
    auth_token: "global-tok"
    auth_header: "X-App-Signature"
    host_format: "masked"
    preferred_ips:
      - "104.16.132.229"
      - "104.16.132.229"
      - "saas.sin.fan"
    domains:
      - "  *.acct1.example.com. "
      - domain: "acct2.example.com"
        auth_token: "tok-2"
        preferred_ips: ["172.64.155.209:443"]
endpoints:
  - name: "ep-1"
    server_addr: "203.0.113.10:40443"
`
	var cfg KotConfig
	if err := yaml.Unmarshal([]byte(rawYAML), &cfg); err != nil {
		t.Fatalf("yaml.Unmarshal failed: %v", err)
	}
	cfg.Normalize()
	if err := cfg.Validate(true); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if len(cfg.XHTTP.CFDynamic.PreferredIPs) != 2 {
		t.Fatalf("expected deduped 2 preferred_ips, got %v", cfg.XHTTP.CFDynamic.PreferredIPs)
	}
	domains := cfg.XHTTP.CFDynamic.ResolvedDomains()
	if len(domains) != 2 {
		t.Fatalf("expected 2 resolved domains, got %+v", domains)
	}
	if domains[0].Domain != "acct1.example.com" || domains[0].AuthToken != "global-tok" {
		t.Fatalf("unexpected domain[0]: %+v", domains[0])
	}
	if domains[1].Domain != "acct2.example.com" || domains[1].AuthToken != "tok-2" || domains[1].PreferredIPs[0] != "172.64.155.209:443" {
		t.Fatalf("unexpected domain[1]: %+v", domains[1])
	}

	// Enabled without auth_token must fail validation.
	en := true
	bad := DefaultKotConfig()
	bad.PSK = "secret"
	bad.XHTTP.CFDynamic = XHTTPCloudflareConfig{Enabled: &en, Domain: "example.com"}
	if err := bad.Validate(false); err == nil {
		t.Fatalf("expected missing auth_token error")
	}
}

func TestPerEndpointTransportSwitch(t *testing.T) {
	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer failed: %v", err)
	}
	h := srv.routes()

	imp, _ := json.Marshal(map[string]string{"uris": "kot://testpsk@example.com:443#node-a"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/uri/import", bytes.NewReader(imp)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import failed: %s", rec.Body.String())
	}

	sw, _ := json.Marshal(map[string]any{"transport": "xhttp", "index": 0})
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/control/transport", bytes.NewReader(sw)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("switch transport failed (%d): %s", rec2.Code, rec2.Body.String())
	}
	kc, _ := srv.KotConfig()
	if kc.Endpoints[0].Transport != "xhttp" {
		t.Fatalf("expected endpoint transport=xhttp, got %q", kc.Endpoints[0].Transport)
	}
}

func TestImportClashRulesYAMLAndText(t *testing.T) {
	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer failed: %v", err)
	}
	h := srv.routes()

	clashYAML := `
rules:
  - DOMAIN-SUFFIX,openai.com,🚀 节点选择
  - DOMAIN-SUFFIX,bilibili.com,🎯 全球直连
  - DOMAIN-KEYWORD,ads,REJECT
  - IP-CIDR,192.168.0.0/16,DIRECT,no-resolve
  - PROCESS-NAME,chrome.exe,DIRECT
  - MATCH,PROXY
`
	body, _ := json.Marshal(map[string]string{
		"text":           clashYAML,
		"mode":           "replace",
		"default_action": "PROXY",
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rules/import-clash", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import clash failed (%d): %s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if int(res["added"].(float64)) != 5 {
		t.Fatalf("expected 5 added rules, got %v", res)
	}
	if int(res["skipped"].(float64)) != 1 {
		t.Fatalf("expected 1 skipped rule (PROCESS-NAME), got %v", res)
	}
}

func TestNormalizeRuleURLAndDefaults(t *testing.T) {
	prim, fb, err := normalizeRuleURL("https://github.com/Loyalsoldier/clash-rules/blob/release/direct.txt")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prim != "https://raw.githubusercontent.com/Loyalsoldier/clash-rules/release/direct.txt" {
		t.Fatalf("unexpected primary: %q", prim)
	}
	if fb != "https://cdn.jsdelivr.net/gh/Loyalsoldier/clash-rules@release/direct.txt" {
		t.Fatalf("unexpected fallback: %q", fb)
	}
	if _, _, err := normalizeRuleURL("file:///etc/passwd"); err == nil {
		t.Fatalf("expected error for non-http scheme")
	}

	defs := DefaultRuleSubscriptions()
	if len(defs) != 22 || defs[0].Tag != "reject" || defs[0].Action != "BLOCK" || defs[len(defs)-1].Tag != "proxy" {
		t.Fatalf("unexpected default subscriptions (len=%d): %+v", len(defs), defs)
	}
	hasAI, hasYT, hasNF, geoipCnt := false, false, false, 0
	for _, d := range defs {
		switch d.Tag {
		case "ai":
			hasAI = true
		case "youtube":
			hasYT = true
		case "netflix":
			hasNF = true
		}
		if d.Category == "geoip" {
			geoipCnt++
		}
	}
	if !hasAI || !hasYT || !hasNF || geoipCnt < 4 {
		t.Fatalf("expected AI, YouTube, Netflix and >=4 GeoIP items in default catalog, got ai=%v yt=%v nf=%v geoip=%d", hasAI, hasYT, hasNF, geoipCnt)
	}
	if got := normalizeRoutingAction("proxy:us-edge-01"); got != "PROXY:us-edge-01" {
		t.Fatalf("normalizeRoutingAction lost case: %q", got)
	}
	if got := normalizeRoutingAction("proxy:@US"); got != "PROXY:@US" {
		t.Fatalf("normalizeRoutingAction @group failed: %q", got)
	}
}

func TestRemoteClashURLImportAndSubscriptionUpdate(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("payload:\n  - '+.openai.com'\n  - 'github.com'\n  - '1.1.8.0/24'\n  - 'PROCESS-NAME,foo'\n"))
	}))
	defer mock.Close()

	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	h := srv.routes()

	// 1. Default subscriptions should be pre-populated with Clash-Verge 19-category catalog + built-in seeds.
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/rules/subscriptions", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET subscriptions failed (%d): %s", getRec.Code, getRec.Body.String())
	}
	var getRes struct {
		Subscriptions []RuleSubscription `json:"subscriptions"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &getRes); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(getRes.Subscriptions) != 22 {
		t.Fatalf("expected 22 default subscriptions, got %d", len(getRes.Subscriptions))
	}

	// 2. Import remote Clash payload YAML from URL pinned to a specific node -> compiles into rule_sets + saves subscription.
	body, _ := json.Marshal(map[string]any{
		"url":               mock.URL + "/custom-proxy.txt",
		"target":            "auto",
		"tag":               "custom-proxy",
		"default_action":    "PROXY:us-node",
		"save_subscription": true,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rules/import-clash", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import remote clash failed (%d): %s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode import: %v", err)
	}
	if res["mode"] != "ruleset" || int(res["added"].(float64)) != 3 || int(res["skipped"].(float64)) != 1 {
		t.Fatalf("unexpected import result: %v", res)
	}
	kc, _ := srv.KotConfig()
	foundCustom := false
	for _, rs := range kc.Routing.RuleSets {
		if rs.Tag == "custom-proxy" && rs.Action == "PROXY:us-node" {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatalf("expected active ruleset custom-proxy with action PROXY:us-node, got %+v", kc.Routing.RuleSets)
	}

	// 3. Assign per-category node/group via PUT /api/rules/subscriptions and verify preservation.
	for i := range getRes.Subscriptions {
		switch getRes.Subscriptions[i].Tag {
		case "ai":
			getRes.Subscriptions[i].Action = "PROXY:@US"
		case "netflix":
			getRes.Subscriptions[i].Action = "PROXY:jp-node"
		}
	}
	putBody, _ := json.Marshal(map[string]any{"subscriptions": getRes.Subscriptions})
	putRec := httptest.NewRecorder()
	h.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/api/rules/subscriptions", bytes.NewReader(putBody)))
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT subscriptions failed (%d): %s", putRec.Code, putRec.Body.String())
	}
	kc2, _ := srv.KotConfig()
	var gotAI, gotNF string
	for _, rs := range kc2.Routing.RuleSets {
		if rs.Tag == "ai" {
			gotAI = rs.Action
		}
		if rs.Tag == "netflix" {
			gotNF = rs.Action
		}
	}
	if gotAI != "PROXY:@US" || gotNF != "PROXY:jp-node" {
		t.Fatalf("expected ai=PROXY:@US netflix=PROXY:jp-node, got ai=%q netflix=%q", gotAI, gotNF)
	}

	// 4. Update single subscription via POST /api/rules/subscriptions/update.
	updBody, _ := json.Marshal(map[string]string{"tag": "ai"})
	// Re-add custom-proxy for mock HTTP update test
	getRes.Subscriptions = append(getRes.Subscriptions, RuleSubscription{
		Tag: "custom-proxy", URL: mock.URL + "/custom-proxy.txt", Action: "PROXY:us-node", Enabled: true,
	})
	putBody2, _ := json.Marshal(map[string]any{"subscriptions": getRes.Subscriptions})
	putRec2 := httptest.NewRecorder()
	h.ServeHTTP(putRec2, httptest.NewRequest(http.MethodPut, "/api/rules/subscriptions", bytes.NewReader(putBody2)))
	if putRec2.Code != http.StatusOK {
		t.Fatalf("PUT subscriptions 2 failed (%d): %s", putRec2.Code, putRec2.Body.String())
	}
	updBody, _ = json.Marshal(map[string]string{"tag": "custom-proxy"})
	updRec := httptest.NewRecorder()
	h.ServeHTTP(updRec, httptest.NewRequest(http.MethodPost, "/api/rules/subscriptions/update", bytes.NewReader(updBody)))
	if updRec.Code != http.StatusOK {
		t.Fatalf("update subscription failed (%d): %s", updRec.Code, updRec.Body.String())
	}
	var updRes struct {
		Updated int `json:"updated"`
	}
	if err := json.Unmarshal(updRec.Body.Bytes(), &updRes); err != nil {
		t.Fatalf("decode update: %v", err)
	}
	if updRes.Updated != 1 {
		t.Fatalf("expected updated=1, got %+v", updRes)
	}

	// 5. Verify native .srs binary rule-set ingestion + auto-update schedule helpers.
	srsMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte{'S', 'R', 'S', 1, 0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01})
	}))
	defer srsMock.Close()
	subsNow := srv.Settings().RuleSubscriptions
	subsNow = append(subsNow, RuleSubscription{
		Tag: "geoip-custom-srs", Category: "geoip", URL: srsMock.URL + "/geoip-cn.srs", Action: "DIRECT", Enabled: true,
	})
	putSrsBody, _ := json.Marshal(map[string]any{
		"subscriptions":              subsNow,
		"auto_update_rules":          true,
		"rule_update_interval_hours": 12,
	})
	putSrsRec := httptest.NewRecorder()
	h.ServeHTTP(putSrsRec, httptest.NewRequest(http.MethodPut, "/api/rules/subscriptions", bytes.NewReader(putSrsBody)))
	if putSrsRec.Code != http.StatusOK {
		t.Fatalf("PUT srs subscription failed (%d): %s", putSrsRec.Code, putSrsRec.Body.String())
	}
	updSrsBody, _ := json.Marshal(map[string]string{"tag": "geoip-custom-srs"})
	updSrsRec := httptest.NewRecorder()
	h.ServeHTTP(updSrsRec, httptest.NewRequest(http.MethodPost, "/api/rules/subscriptions/update", bytes.NewReader(updSrsBody)))
	if updSrsRec.Code != http.StatusOK {
		t.Fatalf("update srs subscription failed (%d): %s", updSrsRec.Code, updSrsRec.Body.String())
	}
	if p := resolveCompiledRuleSetPath(dir, "geoip-custom-srs"); !strings.HasSuffix(p, ".srs") {
		t.Fatalf("expected .srs compiled path, got %q", p)
	}
	ds := srv.Settings()
	if !ds.IsAutoUpdateRulesEnabled() || ds.EffectiveRuleUpdateIntervalHours() != 12 {
		t.Fatalf("expected auto_update_rules=true interval=12, got enabled=%v iv=%d", ds.IsAutoUpdateRulesEnabled(), ds.EffectiveRuleUpdateIntervalHours())
	}
	now := time.Now()
	ds.RulesLastAutoUpdate = now.Format("2006-01-02 15:04:05")
	for i := range ds.RuleSubscriptions {
		ds.RuleSubscriptions[i].LastUpdated = ds.RulesLastAutoUpdate
	}
	if shouldRunRuleAutoUpdate(ds, now.Add(2*time.Hour)) {
		t.Fatalf("should NOT run auto-update 2h after last update when interval=12h")
	}
	if !shouldRunRuleAutoUpdate(ds, now.Add(13*time.Hour)) {
		t.Fatalf("SHOULD run auto-update 13h after last update when interval=12h")
	}
}

func TestKotCFURIRoundTripAndAPI(t *testing.T) {
	raw := "kot-cf://secretTok123@edge.example.com?hdr=X-App-Sig&fmt=dashed&port=8443&path=/assets/sync&ips=104.16.132.229,172.64.155.209&auto_ip=false&plain=true&insecure=false#cf-main"
	ov, err := ParseKotCFURI(raw)
	if err != nil {
		t.Fatalf("ParseKotCFURI failed: %v", err)
	}
	if ov.Domain != "edge.example.com" || ov.AuthToken != "secretTok123" || ov.AuthHeader != "X-App-Sig" || ov.HostFormat != "dashed" || ov.OriginPort != 8443 || ov.Path != "/assets/sync" {
		t.Fatalf("unexpected parsed override: %+v", ov)
	}
	if ov.PlainHTTP == nil || !*ov.PlainHTTP || ov.AutoSelectIP == nil || *ov.AutoSelectIP || ov.InsecureSkipVerify == nil || *ov.InsecureSkipVerify {
		t.Fatalf("unexpected bool overrides: %+v", ov)
	}
	formatted := FormatKotCFURI(ov)
	ov2, err := ParseKotCFURI(formatted)
	if err != nil || ov2.Domain != ov.Domain || ov2.OriginPort != ov.OriginPort || ov2.AuthToken != ov.AuthToken || ov2.Path != ov.Path {
		t.Fatalf("round-trip mismatch: %q -> %+v (err=%v)", formatted, ov2, err)
	}

	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	h := srv.routes()

	// Import single kot-cf:// URI
	impBody, _ := json.Marshal(map[string]any{"text": raw, "replace": true})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/cf/import", bytes.NewReader(impBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/cf/import failed (%d): %s", rec.Code, rec.Body.String())
	}
	kc, _ := srv.KotConfig()
	if !kc.XHTTP.CFDynamic.IsEnabled() || kc.XHTTP.CFDynamic.OriginPort != 8443 || !kc.XHTTP.PlainHTTP {
		t.Fatalf("unexpected global XHTTP after cf import: %+v", kc.XHTTP)
	}

	// Merge a second domain via /api/cf/import -> should promote to domains[] pool
	raw2 := "kot-cf://tok2@edge2.example.com?port=9443"
	imp2, _ := json.Marshal(map[string]any{"text": raw2, "replace": false})
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/cf/import", bytes.NewReader(imp2)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("merge /api/cf/import failed (%d): %s", rec2.Code, rec2.Body.String())
	}
	kc, _ = srv.KotConfig()
	if len(kc.XHTTP.CFDynamic.ResolvedDomains()) != 2 {
		t.Fatalf("expected 2 resolved CF domains after merge, got %+v", kc.XHTTP.CFDynamic.ResolvedDomains())
	}

	// Export via GET /api/cf/export
	expRec := httptest.NewRecorder()
	h.ServeHTTP(expRec, httptest.NewRequest(http.MethodGet, "/api/cf/export", nil))
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET /api/cf/export failed (%d): %s", expRec.Code, expRec.Body.String())
	}
	var expRes struct {
		URIs []string `json:"uris"`
	}
	if err := json.Unmarshal(expRec.Body.Bytes(), &expRes); err != nil || len(expRes.URIs) != 2 {
		t.Fatalf("unexpected export response: %s (err=%v)", expRec.Body.String(), err)
	}
}

func TestActiveNodeSwitch(t *testing.T) {
	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	h := srv.routes()

	// Seed 2 endpoints
	for _, ep := range []EndpointConfig{
		{Name: "jp-1", ServerAddr: "203.0.113.10:443", PSK: "psk1"},
		{Name: "hk-1", ServerAddr: "203.0.113.20:443", PSK: "psk2"},
	} {
		b, _ := json.Marshal(map[string]any{"endpoint": ep})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/endpoints", bytes.NewReader(b)))
		if rec.Code != http.StatusOK {
			t.Fatalf("add endpoint failed (%d): %s", rec.Code, rec.Body.String())
		}
	}

	// Switch active node to hk-1 -> moves hk-1 to endpoints[0] and sets balancer=fallback
	sw, _ := json.Marshal(map[string]string{"name": "hk-1"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/control/active-node", bytes.NewReader(sw)))
	if rec.Code != http.StatusOK {
		t.Fatalf("switch active node failed (%d): %s", rec.Code, rec.Body.String())
	}
	kc, _ := srv.KotConfig()
	if kc.Endpoints[0].Name != "hk-1" || kc.Routing.Balancer != "fallback" || srv.Settings().ActiveNode != "hk-1" {
		t.Fatalf("unexpected state after pin: ep0=%q balancer=%q active=%q", kc.Endpoints[0].Name, kc.Routing.Balancer, srv.Settings().ActiveNode)
	}

	// Switch back to auto-balance
	auto, _ := json.Marshal(map[string]string{"name": ""})
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/control/active-node", bytes.NewReader(auto)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("switch auto failed (%d): %s", rec2.Code, rec2.Body.String())
	}
	kc, _ = srv.KotConfig()
	if kc.Routing.Balancer != "auto" || srv.Settings().ActiveNode != "" {
		t.Fatalf("unexpected state after auto: balancer=%q active=%q", kc.Routing.Balancer, srv.Settings().ActiveNode)
	}
}

func TestSingleActiveRuntimeConfigAndToggle(t *testing.T) {
	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	h := srv.routes()

	for _, ep := range []EndpointConfig{
		{Name: "n1", ServerAddr: "203.0.113.1:443", PSK: "p1"},
		{Name: "n2", ServerAddr: "203.0.113.2:443", PSK: "p2"},
		{Name: "n3", ServerAddr: "203.0.113.3:443", PSK: "p3"},
	} {
		b, _ := json.Marshal(map[string]any{"endpoint": ep})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/endpoints", bytes.NewReader(b)))
		if rec.Code != http.StatusOK {
			t.Fatalf("add endpoint failed: %s", rec.Body.String())
		}
	}

	// SingleActiveMode=true selects ONLY 1 endpoint even when 3 are enabled.
	single := true
	ds := srv.Settings()
	ds.SingleActiveMode = &single
	ds.ActiveNode = "n2"
	kc, _ := srv.KotConfig()
	selected, isSingle := selectRuntimeEndpoints(kc, ds)
	if !isSingle || len(selected) != 1 || selected[0].Name != "n2" {
		t.Fatalf("expected only n2 in single-active mode, got %+v (single=%v)", selected, isSingle)
	}

	// Disable n2 via POST /api/endpoints/toggle -> should clear ActiveNode and skip n2.
	tb, _ := json.Marshal(map[string]any{"name": "n2", "enabled": false})
	tRec := httptest.NewRecorder()
	h.ServeHTTP(tRec, httptest.NewRequest(http.MethodPost, "/api/endpoints/toggle", bytes.NewReader(tb)))
	if tRec.Code != http.StatusOK {
		t.Fatalf("toggle failed (%d): %s", tRec.Code, tRec.Body.String())
	}
	ds = srv.Settings()
	ds.SingleActiveMode = &single
	selected, _ = selectRuntimeEndpoints(kc, ds)
	if len(selected) != 1 || selected[0].Name != "n1" {
		t.Fatalf("expected fallback to n1 after disabling n2, got %+v", selected)
	}

	// Multi-node mode with n2 disabled returns only enabled nodes (n1, n3).
	multi := false
	ds.SingleActiveMode = &multi
	selected, isSingle = selectRuntimeEndpoints(kc, ds)
	if isSingle || len(selected) != 2 || selected[0].Name != "n1" || selected[1].Name != "n3" {
		t.Fatalf("expected [n1 n3] when n2 disabled, got %+v", selected)
	}
}

func TestRawPrivCachePersistsAndResetsOnRootToggle(t *testing.T) {
	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	h := srv.routes()

	var buf bytes.Buffer
	w := &privDetectWriter{dst: &buf, onDeny: sup.recordRawPrivDenied}
	_, _ = w.Write([]byte("2026/12/30 [node-a] Fake-TCP unavailable (AF_PACKET denied); using zero-privilege\n"))
	_, _ = w.Write([]byte("2026/12/30 [node-b] Fake-TCP unavailable (other reason); using zero-privilege\n"))

	ds := srv.Settings()
	if !ds.RawPrivChecked || ds.RawPrivAvailable || ds.RawPrivReason != "AF_PACKET denied" {
		t.Fatalf("expected cached denied reason in memory, got %+v", ds)
	}
	loaded, err := LoadAppSettings(dir)
	if err != nil || !loaded.RawPrivChecked || loaded.RawPrivAvailable || loaded.RawPrivReason != "AF_PACKET denied" {
		t.Fatalf("expected cached denied reason persisted in app.json, got %+v (err=%v)", loaded, err)
	}

	// Updating unrelated setting preserves cached privilege result.
	dsPut := loaded
	dsPut.RawPrivChecked = false
	dsPut.RawPrivReason = ""
	dsPut.DelayTestURL = "http://example.com/204"
	b, _ := json.Marshal(dsPut)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(b)))
	if rec.Code != http.StatusOK || !srv.Settings().RawPrivChecked || srv.Settings().RawPrivReason != "AF_PACKET denied" {
		t.Fatalf("expected unrelated PUT /api/settings to preserve raw priv cache, got code=%d settings=%+v", rec.Code, srv.Settings())
	}

	// Toggling android_use_root clears cached privilege result so root can be re-probed.
	dsPut.AndroidUseRoot = true
	b2, _ := json.Marshal(dsPut)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(b2)))
	if rec2.Code != http.StatusOK || srv.Settings().RawPrivChecked || srv.Settings().RawPrivReason != "" {
		t.Fatalf("expected toggling android_use_root to clear raw priv cache, got code=%d settings=%+v", rec2.Code, srv.Settings())
	}
}

func TestWaitReadyFailsWhenCoreStopped(t *testing.T) {
	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/control/wait-ready", bytes.NewReader([]byte(`{"timeout_ms":2000}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 JSON, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.OK || out.Error == "" {
		t.Fatalf("expected ok=false when core stopped, got %s", rec.Body.String())
	}
}

func TestStopPersistsStoppedStateAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	def := DefaultAppSettings(dir)
	if def.AutoStartCore {
		t.Fatalf("DefaultAppSettings().AutoStartCore should default to false")
	}
	if shouldAutoStartCore(false, def, true, 2) {
		t.Fatalf("default settings must not auto-start core")
	}

	// Simulate an existing user with auto_start_core=true who explicitly clicks Stop,
	// exits the client, and reopens it.
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	srv, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	ds := srv.Settings()
	ds.AutoStartCore = true
	if err := srv.SaveSettingsDirect(ds); err != nil {
		t.Fatalf("SaveSettingsDirect: %v", err)
	}
	if !shouldAutoStartCore(false, srv.Settings(), true, 2) {
		t.Fatalf("expected auto-start when auto_start_core=true and not manually stopped")
	}

	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/control/stop", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("stop failed: %d %s", rec.Code, rec.Body.String())
	}
	reloaded, err := LoadAppSettings(dir)
	if err != nil {
		t.Fatalf("LoadAppSettings: %v", err)
	}
	if !reloaded.UserStoppedCore {
		t.Fatalf("expected UserStoppedCore=true persisted after /api/control/stop")
	}
	if shouldAutoStartCore(false, reloaded, true, 2) {
		t.Fatalf("must not auto-start after user manually stopped core before exiting")
	}
	// Explicit CLI -auto-start (e.g. Android VpnService) still overrides.
	if !shouldAutoStartCore(true, reloaded, true, 2) {
		t.Fatalf("explicit CLI -auto-start should still start core")
	}
}

func TestProbeViaRunningKotDelay(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/delay" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("name"); got != "jp-node" {
			t.Errorf("unexpected name query: %q", got)
		}
		if got := r.URL.Query().Get("url"); got != "http://cp.cloudflare.com/generate_204" {
			t.Errorf("unexpected url query: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"name":"jp-node","delay":87,"latency_ms":87,"status_code":204,"transport":"faketcp-l2"}`))
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	res, ok := probeViaRunningKotDelay(context.Background(), addr, "jp-node", "http://cp.cloudflare.com/generate_204", 5*time.Second)
	if !ok || !res.OK {
		t.Fatalf("expected handled OK result, got ok=%v res=%+v", ok, res)
	}
	if res.LatencyMs != 87 || res.StatusCode != 204 || res.Method != "http:faketcp-l2" {
		t.Fatalf("unexpected probe result: %+v", res)
	}
}

func TestShouldAttemptWindowsElevation(t *testing.T) {
	if !shouldAttemptWindowsElevation("windows", false, false, 1234) {
		t.Fatalf("expected unprivileged Windows GUI launch with appPID to prompt UAC")
	}
	if shouldAttemptWindowsElevation("windows", true, false, 1234) {
		t.Fatalf("already-privileged Windows launch must not prompt UAC")
	}
	if shouldAttemptWindowsElevation("windows", false, true, 1234) {
		t.Fatalf("-no-elevate launch must not prompt UAC again")
	}
	if shouldAttemptWindowsElevation("windows", false, false, 0) {
		t.Fatalf("CLI/test launch without -app-pid must not prompt UAC")
	}
	if shouldAttemptWindowsElevation("linux", false, false, 1234) {
		t.Fatalf("non-Windows launch must not prompt Windows UAC")
	}
}

func TestDowngradeUnprivilegedWindowsTransport(t *testing.T) {
	cfg := DefaultKotConfig()
	cfg.Transport = "faketcp"
	cfg.Endpoints = []EndpointConfig{
		{Name: "a", Transport: "faketcp"},
		{Name: "b", Transport: "auto"},
		{Name: "c", Transport: "xhttp"},
	}
	if !downgradeUnprivilegedWindowsTransport(&cfg) {
		t.Fatalf("expected faketcp config to downgrade")
	}
	if cfg.Transport != "auto" || cfg.Endpoints[0].Transport != "auto" {
		t.Fatalf("expected faketcp downgraded to auto, got global=%q ep0=%q", cfg.Transport, cfg.Endpoints[0].Transport)
	}
	if cfg.Endpoints[1].Transport != "auto" || cfg.Endpoints[2].Transport != "xhttp" {
		t.Fatalf("unexpected mutation of non-faketcp endpoints: %+v", cfg.Endpoints)
	}
	if downgradeUnprivilegedWindowsTransport(&cfg) {
		t.Fatalf("second downgrade call should report unchanged")
	}
}

func TestNeedsCoreFullRestartAndWintunLookup(t *testing.T) {
	base := DefaultKotConfig()
	same := base
	same.Routing.Mode = "global"
	if needsCoreFullRestart(base, same) {
		t.Fatalf("routing mode change should hot-reload, not full-restart")
	}
	tunChg := base
	tunChg.TUN.Enabled = true
	if !needsCoreFullRestart(base, tunChg) {
		t.Fatalf("TUN toggle must trigger full restart")
	}
	spChg := base
	spChg.SysProxy.Enabled = true
	if !needsCoreFullRestart(base, spChg) {
		t.Fatalf("SysProxy toggle must trigger full restart")
	}
	if _, err := extractVerifiedWintunDLL([]byte("not-a-valid-zip"), "amd64"); err == nil {
		t.Fatalf("expected SHA-256 mismatch error for bogus zip")
	}
}

func TestDarwinLaunchDaemonElevationHelpers(t *testing.T) {
	args := []string{
		"-data-dir", "/Users/alice/Library/Application Support/kot",
		"-listen", "127.0.0.1:18082",
		"-no-elevate",
		"-wait-pid", "4242",
		"-kot-bin", "/Users/alice/Downloads/kot.app/Contents/Resources/kot",
		"-app-bin", "/Users/alice/Downloads/kot.app/Contents/MacOS/kot-client",
		"-app-pid", "4200",
		"-auto-start",
	}
	stagedCtl := "/Library/Application Support/kot/elevated/kotctl"
	stagedKot := "/Library/Application Support/kot/elevated/kot"
	daemonArgs, dataDir, origKot := prepareDarwinElevateArgs(args, stagedCtl, stagedKot)
	if dataDir != "/Users/alice/Library/Application Support/kot" {
		t.Fatalf("unexpected dataDir: %q", dataDir)
	}
	if origKot != "/Users/alice/Downloads/kot.app/Contents/Resources/kot" {
		t.Fatalf("unexpected origKot: %q", origKot)
	}
	if len(daemonArgs) == 0 || daemonArgs[0] != stagedCtl {
		t.Fatalf("expected staged kotctl as argv[0], got %+v", daemonArgs)
	}
	joined := strings.Join(daemonArgs, "\x00")
	if !strings.Contains(joined, "-kot-bin\x00"+stagedKot) {
		t.Fatalf("expected -kot-bin rewritten to staged path, got %+v", daemonArgs)
	}
	if !strings.Contains(joined, "-wait-pid\x004242") {
		t.Fatalf("expected -wait-pid preserved, got %+v", daemonArgs)
	}

	plist := buildDarwinLaunchDaemonPlist(darwinLaunchDaemonLabel, append(daemonArgs, "a&b<c>"), dataDir+"/elevated-kotctl.log")
	for _, want := range []string{
		"<string>io.github.filefox.kot.ctl</string>",
		"<string>/Users/alice/Library/Application Support/kot</string>",
		"<string>a&amp;b&lt;c&gt;</string>",
		"<key>RunAtLoad</key>\n  <false/>",
		"<key>KeepAlive</key>\n  <false/>",
		"<key>StandardErrorPath</key>",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}

	sh := buildDarwinElevateShellScript("/Users/alice/Downloads/kot.app/Contents/Resources/kotctl", origKot, "/tmp/test.plist", dataDir+"/elevated-kotctl.log")
	for _, want := range []string{
		"/bin/launchctl bootout system/io.github.filefox.kot.ctl",
		"rm -f '/Library/Application Support/kot/elevated/kotctl'",
		"rm -f '/Library/Application Support/kot/elevated/kot'",
		"/bin/launchctl bootstrap system '/Library/LaunchDaemons/io.github.filefox.kot.ctl.plist'",
		"/bin/launchctl kickstart -k system/io.github.filefox.kot.ctl",
	} {
		if !strings.Contains(sh, want) {
			t.Fatalf("elevate shell script missing %q:\n%s", want, sh)
		}
	}
}
