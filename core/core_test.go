package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
