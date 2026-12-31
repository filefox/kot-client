package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	RecommendedCoreVersion = "v3.0.0"
	DefaultMixedListen     = "127.0.0.1:7890"
	DefaultDNSListen       = "127.0.0.1:1053"
	DefaultProviderListen  = "127.0.0.1:18080"
	DefaultTLSSNI          = "www.microsoft.com"
	DefaultTLSFingerprint  = "chrome"
	DefaultCipher          = "auto"
	DefaultKCPMode         = "brutal"
	DefaultKCPMTU          = 1350
	DefaultDataShards      = 10
	DefaultParityShards    = 3
	MinKCPMTU              = 256
	MaxPlaintextMTU        = 1435
	MaxPlaintextMTUV6      = 1415
	TLSExtraOverhead       = 4
	FECHeaderOverhead      = 8
	DefaultXHTTPPath       = "/api/v2/stream"
)

// StripeConns accepts "auto"/""/0 or an explicit integer in [1, 8].
type StripeConns int

func (s *StripeConns) UnmarshalYAML(value *yaml.Node) error {
	if value == nil || (value.Kind == yaml.ScalarNode && value.Tag == "!!null") {
		*s = 0
		return nil
	}
	if value.Kind == yaml.ScalarNode && value.Tag == "!!str" {
		txt := strings.TrimSpace(strings.ToLower(value.Value))
		if txt == "" || txt == "auto" {
			*s = 0
			return nil
		}
		n, err := strconv.Atoi(txt)
		if err != nil {
			return fmt.Errorf("invalid stripe_conns %q: must be \"auto\" or an integer in [0, 8]", value.Value)
		}
		*s = StripeConns(n)
		return nil
	}
	var n int
	if err := value.Decode(&n); err != nil {
		return fmt.Errorf("invalid stripe_conns %q: must be \"auto\" or an integer in [0, 8]", value.Value)
	}
	*s = StripeConns(n)
	return nil
}

func (s StripeConns) MarshalYAML() (any, error) {
	if s == 0 {
		return "auto", nil
	}
	return int(s), nil
}

func (s *StripeConns) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = 0
		return nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		txt := strings.TrimSpace(strings.ToLower(str))
		if txt == "" || txt == "auto" {
			*s = 0
			return nil
		}
		n, err := strconv.Atoi(txt)
		if err != nil {
			return fmt.Errorf("invalid stripe_conns %q", str)
		}
		*s = StripeConns(n)
		return nil
	}
	var num float64
	if err := json.Unmarshal(data, &num); err == nil {
		n := int(num)
		if float64(n) != num {
			return fmt.Errorf("invalid stripe_conns %v", num)
		}
		*s = StripeConns(n)
		return nil
	}
	return fmt.Errorf("invalid stripe_conns %s", trimmed)
}

func (s StripeConns) MarshalJSON() ([]byte, error) {
	if s == 0 {
		return json.Marshal("auto")
	}
	return json.Marshal(int(s))
}

// KotConfig mirrors kot v3.0.0 client.yaml cleanly with zero duplicate router state.
type KotConfig struct {
	Mode               string              `yaml:"mode" json:"mode"`
	PSK                string              `yaml:"psk,omitempty" json:"psk,omitempty"`
	Cipher             string              `yaml:"cipher,omitempty" json:"cipher,omitempty"`
	Interface          string              `yaml:"interface,omitempty" json:"interface,omitempty"`
	OutboundInterface  string              `yaml:"outbound_interface,omitempty" json:"outbound_interface,omitempty"`
	LocalIP            string              `yaml:"local_ip,omitempty" json:"local_ip,omitempty"`
	GatewayMAC         string              `yaml:"gateway_mac,omitempty" json:"gateway_mac,omitempty"`
	VerifyChecksum     *bool               `yaml:"verify_checksum,omitempty" json:"verify_checksum,omitempty"`
	KeepaliveInterval  string              `yaml:"keepalive_interval,omitempty" json:"keepalive_interval,omitempty"`
	SessionTimeout     string              `yaml:"session_timeout,omitempty" json:"session_timeout,omitempty"`
	PendingLimit       int                 `yaml:"pending_limit,omitempty" json:"pending_limit,omitempty"`
	PendingTimeout     string              `yaml:"pending_timeout,omitempty" json:"pending_timeout,omitempty"`
	DNSRefreshInterval string              `yaml:"dns_refresh_interval,omitempty" json:"dns_refresh_interval,omitempty"`
	ConnNum            int                 `yaml:"conn_num,omitempty" json:"conn_num,omitempty"`
	StripeConns        StripeConns         `yaml:"stripe_conns,omitempty" json:"stripe_conns"`
	Transport          string              `yaml:"transport,omitempty" json:"transport,omitempty"`
	PortHop            PortHopConfig       `yaml:"port_hop,omitempty" json:"port_hop,omitempty"`
	Datagram           DatagramConfig      `yaml:"datagram,omitempty" json:"datagram,omitempty"`
	DropWindow         DropWindowConfig    `yaml:"drop_window,omitempty" json:"drop_window,omitempty"`
	UDP                UDPTransportConfig  `yaml:"udp,omitempty" json:"udp,omitempty"`
	XHTTP              XHTTPTransportConf  `yaml:"xhttp,omitempty" json:"xhttp,omitempty"`
	TLS                TLSConfig           `yaml:"tls" json:"tls"`
	KCP                KCPOptions          `yaml:"kcp" json:"kcp"`
	Mixed              MixedConfig         `yaml:"mixed,omitempty" json:"mixed,omitempty"`
	SysProxy           SysProxyConfig      `yaml:"sysproxy,omitempty" json:"sysproxy,omitempty"`
	TUN                TUNConfig           `yaml:"tun,omitempty" json:"tun,omitempty"`
	TProxy             TProxyConfig        `yaml:"tproxy,omitempty" json:"tproxy,omitempty"`
	DNS                DNSConfig           `yaml:"dns,omitempty" json:"dns,omitempty"`
	Routing            RoutingConfig       `yaml:"routing,omitempty" json:"routing,omitempty"`
	ClashProvider      ClashProviderConfig `yaml:"clash_provider,omitempty" json:"clash_provider,omitempty"`
	Endpoints          []EndpointConfig    `yaml:"endpoints" json:"endpoints"`
}

type PortHopConfig struct {
	Enabled     *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	MinInterval string `yaml:"min_interval,omitempty" json:"min_interval,omitempty"`
	MaxInterval string `yaml:"max_interval,omitempty" json:"max_interval,omitempty"`
	MaxBytesMB  int    `yaml:"max_bytes_mb,omitempty" json:"max_bytes_mb,omitempty"`
}

type DatagramConfig struct {
	Enabled    *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	FEC        string `yaml:"fec,omitempty" json:"fec,omitempty"`
	NATTimeout string `yaml:"nat_timeout,omitempty" json:"nat_timeout,omitempty"`
}

type DropWindowConfig struct {
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

type UDPTransportConfig struct {
	Obfuscate      string `yaml:"obfuscate,omitempty" json:"obfuscate,omitempty"`
	MasqueradeAddr string `yaml:"masquerade_addr,omitempty" json:"masquerade_addr,omitempty"`
	MaxBindPorts   int    `yaml:"max_bind_ports,omitempty" json:"max_bind_ports,omitempty"`
}

type XHTTPCloudflareDomain struct {
	Domain       string   `yaml:"domain" json:"domain"`
	AuthToken    string   `yaml:"auth_token,omitempty" json:"auth_token,omitempty"`
	AuthHeader   string   `yaml:"auth_header,omitempty" json:"auth_header,omitempty"`
	HostFormat   string   `yaml:"host_format,omitempty" json:"host_format,omitempty"`
	OriginPort   uint16   `yaml:"origin_port,omitempty" json:"origin_port,omitempty"`
	PreferredIPs []string `yaml:"preferred_ips,omitempty" json:"preferred_ips,omitempty"`
	AutoSelectIP *bool    `yaml:"auto_select_ip,omitempty" json:"auto_select_ip,omitempty"`
}

func (d *XHTTPCloudflareDomain) UnmarshalYAML(value *yaml.Node) error {
	if value == nil {
		return nil
	}
	if value.Kind == yaml.ScalarNode && value.Tag == "!!str" {
		d.Domain = value.Value
		return nil
	}
	type rawDomain XHTTPCloudflareDomain
	var raw rawDomain
	if err := value.Decode(&raw); err != nil {
		return err
	}
	*d = XHTTPCloudflareDomain(raw)
	return nil
}

type XHTTPCloudflareConfig struct {
	Enabled      *bool                   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Domain       string                  `yaml:"domain,omitempty" json:"domain,omitempty"`
	AuthToken    string                  `yaml:"auth_token,omitempty" json:"auth_token,omitempty"`
	AuthHeader   string                  `yaml:"auth_header,omitempty" json:"auth_header,omitempty"`
	HostFormat   string                  `yaml:"host_format,omitempty" json:"host_format,omitempty"`
	OriginPort   uint16                  `yaml:"origin_port,omitempty" json:"origin_port,omitempty"`
	PreferredIPs []string                `yaml:"preferred_ips,omitempty" json:"preferred_ips,omitempty"`
	AutoSelectIP *bool                   `yaml:"auto_select_ip,omitempty" json:"auto_select_ip,omitempty"`
	Domains      []XHTTPCloudflareDomain `yaml:"domains,omitempty" json:"domains,omitempty"`
}

func (x XHTTPCloudflareConfig) IsEnabled() bool {
	return x.Enabled != nil && *x.Enabled
}

func (x XHTTPCloudflareConfig) ResolvedDomains() []XHTTPCloudflareDomain {
	rawList := make([]XHTTPCloudflareDomain, 0, len(x.Domains)+1)
	if d := NormalizeWildcardDomain(x.Domain); d != "" {
		rawList = append(rawList, XHTTPCloudflareDomain{
			Domain:       d,
			AuthToken:    strings.TrimSpace(x.AuthToken),
			AuthHeader:   strings.TrimSpace(x.AuthHeader),
			HostFormat:   strings.ToLower(strings.TrimSpace(x.HostFormat)),
			OriginPort:   x.OriginPort,
			PreferredIPs: normalizePreferredIPList(x.PreferredIPs),
			AutoSelectIP: x.AutoSelectIP,
		})
	}
	for _, entry := range x.Domains {
		d := NormalizeWildcardDomain(entry.Domain)
		if d == "" {
			continue
		}
		tok := strings.TrimSpace(entry.AuthToken)
		if tok == "" {
			tok = strings.TrimSpace(x.AuthToken)
		}
		hdr := strings.TrimSpace(entry.AuthHeader)
		if hdr == "" {
			hdr = strings.TrimSpace(x.AuthHeader)
		}
		fm := strings.ToLower(strings.TrimSpace(entry.HostFormat))
		if fm == "" {
			fm = strings.ToLower(strings.TrimSpace(x.HostFormat))
		}
		origPort := entry.OriginPort
		if origPort == 0 {
			origPort = x.OriginPort
		}
		prefs := normalizePreferredIPList(entry.PreferredIPs)
		if len(prefs) == 0 && len(x.PreferredIPs) > 0 {
			prefs = normalizePreferredIPList(x.PreferredIPs)
		}
		autoSel := entry.AutoSelectIP
		if autoSel == nil {
			autoSel = x.AutoSelectIP
		}
		rawList = append(rawList, XHTTPCloudflareDomain{
			Domain:       d,
			AuthToken:    tok,
			AuthHeader:   hdr,
			HostFormat:   fm,
			OriginPort:   origPort,
			PreferredIPs: prefs,
			AutoSelectIP: autoSel,
		})
	}
	if len(rawList) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(rawList))
	out := make([]XHTTPCloudflareDomain, 0, len(rawList))
	for _, item := range rawList {
		if seen[item.Domain] {
			continue
		}
		seen[item.Domain] = true
		out = append(out, item)
	}
	return out
}

func NormalizeWildcardDomain(raw string) string {
	d := strings.ToLower(strings.TrimSpace(raw))
	d = strings.TrimPrefix(d, "*.")
	d = strings.TrimSuffix(d, ".")
	return strings.TrimSpace(d)
}

func normalizePreferredIPList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		seen[strings.ToLower(v)] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeCFConfig(cf *XHTTPCloudflareConfig) {
	if cf == nil {
		return
	}
	cf.Domain = NormalizeWildcardDomain(cf.Domain)
	cf.AuthToken = strings.TrimSpace(cf.AuthToken)
	cf.AuthHeader = strings.TrimSpace(cf.AuthHeader)
	cf.HostFormat = strings.ToLower(strings.TrimSpace(cf.HostFormat))
	cf.PreferredIPs = normalizePreferredIPList(cf.PreferredIPs)
	if len(cf.Domains) > 0 {
		cleaned := make([]XHTTPCloudflareDomain, 0, len(cf.Domains))
		for _, item := range cf.Domains {
			d := NormalizeWildcardDomain(item.Domain)
			if d == "" {
				continue
			}
			item.Domain = d
			item.AuthToken = strings.TrimSpace(item.AuthToken)
			item.AuthHeader = strings.TrimSpace(item.AuthHeader)
			item.HostFormat = strings.ToLower(strings.TrimSpace(item.HostFormat))
			item.PreferredIPs = normalizePreferredIPList(item.PreferredIPs)
			cleaned = append(cleaned, item)
		}
		cf.Domains = cleaned
	}
}

type XHTTPTransportConf struct {
	Listen             string                `yaml:"listen,omitempty" json:"listen,omitempty"`
	Path               string                `yaml:"path,omitempty" json:"path,omitempty"`
	Host               string                `yaml:"host,omitempty" json:"host,omitempty"`
	Proxy              string                `yaml:"proxy,omitempty" json:"proxy,omitempty"`
	InsecureSkipVerify *bool                 `yaml:"insecure_skip_verify,omitempty" json:"insecure_skip_verify,omitempty"`
	PlainHTTP          bool                  `yaml:"plain_http,omitempty" json:"plain_http,omitempty"`
	CFDynamic          XHTTPCloudflareConfig `yaml:"cf_dynamic,omitempty" json:"cf_dynamic,omitempty"`
}

type TLSConfig struct {
	Enabled     bool     `yaml:"enabled" json:"enabled"`
	SNI         string   `yaml:"sni,omitempty" json:"sni,omitempty"`
	ALPN        []string `yaml:"alpn,omitempty" json:"alpn,omitempty"`
	Fingerprint string   `yaml:"fingerprint,omitempty" json:"fingerprint,omitempty"`
}

type KCPOptions struct {
	Mode                 string  `yaml:"mode,omitempty" json:"mode,omitempty"`
	MTU                  int     `yaml:"mtu,omitempty" json:"mtu,omitempty"`
	SndWnd               int     `yaml:"sndwnd,omitempty" json:"sndwnd,omitempty"`
	RcvWnd               int     `yaml:"rcvwnd,omitempty" json:"rcvwnd,omitempty"`
	DataShards           int     `yaml:"data_shards,omitempty" json:"data_shards,omitempty"`
	ParityShards         int     `yaml:"parity_shards,omitempty" json:"parity_shards,omitempty"`
	AutoFEC              *bool   `yaml:"auto_fec,omitempty" json:"auto_fec,omitempty"`
	FECMemoryPath        string  `yaml:"fec_memory_path,omitempty" json:"fec_memory_path,omitempty"`
	AutoTune             *bool   `yaml:"auto_tune,omitempty" json:"auto_tune,omitempty"`
	Interval             int     `yaml:"interval,omitempty" json:"interval,omitempty"`
	Resend               *int    `yaml:"resend,omitempty" json:"resend,omitempty"`
	NoDelay              *int    `yaml:"nodelay,omitempty" json:"nodelay,omitempty"`
	NC                   *int    `yaml:"nc,omitempty" json:"nc,omitempty"`
	ACKNoDelay           *bool   `yaml:"ack_nodelay,omitempty" json:"ack_nodelay,omitempty"`
	BandwidthMbps        int     `yaml:"bandwidth_mbps,omitempty" json:"bandwidth_mbps,omitempty"`
	MaxBandwidthMbps     int     `yaml:"max_bandwidth_mbps,omitempty" json:"max_bandwidth_mbps,omitempty"`
	MaxDownBandwidthMbps int     `yaml:"max_down_bandwidth_mbps,omitempty" json:"max_down_bandwidth_mbps,omitempty"`
	MaxUpBandwidthMbps   int     `yaml:"max_up_bandwidth_mbps,omitempty" json:"max_up_bandwidth_mbps,omitempty"`
	BrutalMaxLoss        float64 `yaml:"brutal_max_loss,omitempty" json:"brutal_max_loss,omitempty"`
	BrutalBurstKB        int     `yaml:"brutal_burst_kb,omitempty" json:"brutal_burst_kb,omitempty"`
}

type MixedConfig struct {
	Listen   string `yaml:"listen,omitempty" json:"listen,omitempty"`
	Username string `yaml:"username,omitempty" json:"username,omitempty"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"`
	UUID     string `yaml:"uuid,omitempty" json:"uuid,omitempty"`
}

type SysProxyConfig struct {
	Enabled bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Bypass  []string `yaml:"bypass,omitempty" json:"bypass,omitempty"`
}

type TUNConfig struct {
	Enabled       bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Name          string   `yaml:"name,omitempty" json:"name,omitempty"`
	Address       string   `yaml:"address,omitempty" json:"address,omitempty"`
	Address6      string   `yaml:"address6,omitempty" json:"address6,omitempty"`
	MTU           int      `yaml:"mtu,omitempty" json:"mtu,omitempty"`
	AutoRoute     *bool    `yaml:"auto_route,omitempty" json:"auto_route,omitempty"`
	FWMark        uint32   `yaml:"fwmark,omitempty" json:"fwmark,omitempty"`
	RouteTable    int      `yaml:"route_table,omitempty" json:"route_table,omitempty"`
	HijackDNS     *bool    `yaml:"hijack_dns,omitempty" json:"hijack_dns,omitempty"`
	StrictRoute   bool     `yaml:"strict_route,omitempty" json:"strict_route,omitempty"`
	ExcludedCIDRs []string `yaml:"excluded_cidrs,omitempty" json:"excluded_cidrs,omitempty"`
}

type TProxyConfig struct {
	Enabled       bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Listen        string   `yaml:"listen,omitempty" json:"listen,omitempty"`
	Listen6       string   `yaml:"listen6,omitempty" json:"listen6,omitempty"`
	AutoRules     *bool    `yaml:"auto_rules,omitempty" json:"auto_rules,omitempty"`
	LanOnly       bool     `yaml:"lan_only,omitempty" json:"lan_only,omitempty"`
	TProxyMark    uint32   `yaml:"tproxy_mark,omitempty" json:"tproxy_mark,omitempty"`
	BypassMark    uint32   `yaml:"bypass_mark,omitempty" json:"bypass_mark,omitempty"`
	RouteTable    int      `yaml:"route_table,omitempty" json:"route_table,omitempty"`
	ExcludedCIDRs []string `yaml:"excluded_cidrs,omitempty" json:"excluded_cidrs,omitempty"`
}

type DNSConfig struct {
	Enabled      *bool    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Listen       string   `yaml:"listen,omitempty" json:"listen,omitempty"`
	Direct       []string `yaml:"direct,omitempty" json:"direct,omitempty"`
	Proxy        []string `yaml:"proxy,omitempty" json:"proxy,omitempty"`
	FakeIP       *bool    `yaml:"fake_ip,omitempty" json:"fake_ip,omitempty"`
	FakeIPRange  string   `yaml:"fake_ip_range,omitempty" json:"fake_ip_range,omitempty"`
	FakeIPRange6 string   `yaml:"fake_ip_range6,omitempty" json:"fake_ip_range6,omitempty"`
	CacheSize    int      `yaml:"cache_size,omitempty" json:"cache_size,omitempty"`
}

type RuleSetConfig struct {
	Tag    string `yaml:"tag,omitempty" json:"tag,omitempty"`
	Path   string `yaml:"path" json:"path"`
	Action string `yaml:"action" json:"action"`
}

type RoutingConfig struct {
	Mode          string          `yaml:"mode,omitempty" json:"mode,omitempty"`
	Sniff         *bool           `yaml:"sniff,omitempty" json:"sniff,omitempty"`
	Balancer      string          `yaml:"balancer,omitempty" json:"balancer,omitempty"`
	BuiltinRules  *bool           `yaml:"builtin_rules,omitempty" json:"builtin_rules,omitempty"`
	DirectDomains []string        `yaml:"direct_domains,omitempty" json:"direct_domains,omitempty"`
	ProxyDomains  []string        `yaml:"proxy_domains,omitempty" json:"proxy_domains,omitempty"`
	BlockDomains  []string        `yaml:"block_domains,omitempty" json:"block_domains,omitempty"`
	DirectCIDRs   []string        `yaml:"direct_cidrs,omitempty" json:"direct_cidrs,omitempty"`
	ProxyCIDRs    []string        `yaml:"proxy_cidrs,omitempty" json:"proxy_cidrs,omitempty"`
	BlockCIDRs    []string        `yaml:"block_cidrs,omitempty" json:"block_cidrs,omitempty"`
	RuleSets      []RuleSetConfig `yaml:"rule_sets,omitempty" json:"rule_sets,omitempty"`
	Rules         []string        `yaml:"rules,omitempty" json:"rules,omitempty"`
}

type ClashProviderConfig struct {
	Listen     string `yaml:"listen,omitempty" json:"listen,omitempty"`
	PublicHost string `yaml:"public_host,omitempty" json:"public_host,omitempty"`
}

type EndpointConfig struct {
	Name        string              `yaml:"name" json:"name"`
	Group       string              `yaml:"group,omitempty" json:"group,omitempty"`
	ServerAddr  string              `yaml:"server_addr" json:"server_addr"`
	ServerPorts []string            `yaml:"server_ports,omitempty" json:"server_ports,omitempty"`
	PSK         string              `yaml:"psk,omitempty" json:"psk,omitempty"`
	Cipher      string              `yaml:"cipher,omitempty" json:"cipher,omitempty"`
	ConnNum     int                 `yaml:"conn_num,omitempty" json:"conn_num,omitempty"`
	StripeConns *StripeConns        `yaml:"stripe_conns,omitempty" json:"stripe_conns,omitempty"`
	Transport   string              `yaml:"transport,omitempty" json:"transport,omitempty"`
	PortHop     *PortHopConfig      `yaml:"port_hop,omitempty" json:"port_hop,omitempty"`
	Datagram    *DatagramConfig     `yaml:"datagram,omitempty" json:"datagram,omitempty"`
	DropWindow  *DropWindowConfig   `yaml:"drop_window,omitempty" json:"drop_window,omitempty"`
	UDP         *UDPTransportConfig `yaml:"udp,omitempty" json:"udp,omitempty"`
	XHTTP       *XHTTPTransportConf `yaml:"xhttp,omitempty" json:"xhttp,omitempty"`
	TLS         *TLSConfig          `yaml:"tls,omitempty" json:"tls,omitempty"`
	KCP         *KCPOptions         `yaml:"kcp,omitempty" json:"kcp,omitempty"`
	SOCKS5      *SOCKS5Inbound      `yaml:"socks5,omitempty" json:"socks5,omitempty"`
	HTTP        *HTTPInbound        `yaml:"http,omitempty" json:"http,omitempty"`
	VLESS       *VLESSInbound       `yaml:"vless,omitempty" json:"vless,omitempty"`
	Forward     *ForwardInbound     `yaml:"forward,omitempty" json:"forward,omitempty"`
}

type VLESSInbound struct {
	Listen string `yaml:"listen" json:"listen"`
	UUID   string `yaml:"uuid" json:"uuid"`
}

type HTTPInbound struct {
	Listen   string `yaml:"listen" json:"listen"`
	Username string `yaml:"username,omitempty" json:"username,omitempty"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"`
}

type SOCKS5Inbound struct {
	Listen   string `yaml:"listen" json:"listen"`
	Username string `yaml:"username,omitempty" json:"username,omitempty"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"`
}

type ForwardInbound struct {
	Listen string `yaml:"listen" json:"listen"`
	Target string `yaml:"target" json:"target"`
}

// RuleSubscription defines a remote Clash/YAML rule-provider subscription compiled into kot rule_sets.
type RuleSubscription struct {
	Tag          string `json:"tag"`
	Name         string `json:"name,omitempty"`
	Category     string `json:"category,omitempty"` // ai | streaming | service | base | custom
	Icon         string `json:"icon,omitempty"`
	URL          string `json:"url"`
	Action       string `json:"action"` // DIRECT | PROXY | BLOCK | PROXY:<name> | PROXY:@<group>
	Enabled      bool   `json:"enabled"`
	EntryCount   int    `json:"entry_count,omitempty"`
	LastUpdated  string `json:"last_updated,omitempty"`
	LastError    string `json:"last_error,omitempty"`
	DefaultBuilt bool   `json:"is_default,omitempty"`
}

const currentRuleCatalogVersion = 3

// AppSettings stores UI & platform preferences separate from kot's client.yaml.
type AppSettings struct {
	KotBinaryPath           string             `json:"kot_binary_path"`
	KotConfigPath           string             `json:"kot_config_path"`
	AutoStartCore           bool               `json:"auto_start_core"`
	UserStoppedCore         bool               `json:"user_stopped_core,omitempty"`
	AllowLAN                bool               `json:"allow_lan"`
	DelayTestURL            string             `json:"delay_test_url"`
	NodeGroups              map[string]string  `json:"node_groups,omitempty"`
	ActiveNode              string             `json:"active_node,omitempty"`
	DisabledNodes           map[string]bool    `json:"disabled_nodes,omitempty"`
	SingleActiveMode        *bool              `json:"single_active_mode,omitempty"`
	RuleCatalogVersion      int                `json:"rule_catalog_version,omitempty"`
	RuleSubscriptions       []RuleSubscription `json:"rule_subscriptions,omitempty"`
	AutoUpdateRules         *bool              `json:"auto_update_rules,omitempty"`
	RuleUpdateIntervalHours int                `json:"rule_update_interval_hours,omitempty"`
	RulesLastAutoUpdate     string             `json:"rules_last_auto_update,omitempty"`
	AndroidProxyMode    string             `json:"android_proxy_mode"` // vpn | proxy
	AndroidUseRoot      bool               `json:"android_use_root"`
	AndroidPerAppMode   string             `json:"android_per_app_mode"` // all | allow | bypass
	AndroidPerAppPkgs   []string           `json:"android_per_app_pkgs,omitempty"`
	AndroidBypassLAN    bool               `json:"android_bypass_lan"`
	AndroidVPNMTU       int                `json:"android_vpn_mtu"`
	AndroidDNS          string             `json:"android_dns"`
	PreferSystemProxyOn bool               `json:"prefer_system_proxy"`
	FakeIPMigrated      bool               `json:"fake_ip_migrated,omitempty"`
	RawPrivChecked      bool               `json:"raw_priv_checked,omitempty"`
	RawPrivAvailable    bool               `json:"raw_priv_available,omitempty"`
	RawPrivReason       string             `json:"raw_priv_reason,omitempty"`
	AutoCheckUpdate     *bool              `json:"auto_check_update,omitempty"`
	AutoUpdate          *bool              `json:"auto_update,omitempty"`
	IncludePrerelease   *bool              `json:"include_prerelease,omitempty"`
	IgnoredVersion      string             `json:"ignored_version,omitempty"`
	UpdateMirrorURL     string             `json:"update_mirror_url,omitempty"`
}

func boolPtr(v bool) *bool { return &v }

func (s AppSettings) IsAutoCheckUpdate() bool {
	return s.AutoCheckUpdate == nil || *s.AutoCheckUpdate
}

func (s AppSettings) IsAutoUpdate() bool {
	return s.AutoUpdate == nil || *s.AutoUpdate
}

func (s AppSettings) IsIncludePrerelease() bool {
	if s.IncludePrerelease != nil {
		return *s.IncludePrerelease
	}
	return strings.Contains(version, "-") || strings.HasPrefix(strings.TrimPrefix(version, "v"), "0.")
}

func (s AppSettings) IsSingleActiveMode() bool {
	if s.SingleActiveMode != nil {
		return *s.SingleActiveMode
	}
	return runtime.GOOS == "android" || runtime.GOOS == "ios"
}

func (s AppSettings) IsNodeEnabled(name string) bool {
	if s.DisabledNodes == nil {
		return true
	}
	return !s.DisabledNodes[name]
}

func (s AppSettings) IsAutoUpdateRulesEnabled() bool {
	if s.AutoUpdateRules == nil {
		return true
	}
	return *s.AutoUpdateRules
}

func (s AppSettings) EffectiveRuleUpdateIntervalHours() int {
	h := s.RuleUpdateIntervalHours
	if h <= 0 {
		return 24
	}
	if h < 1 {
		return 1
	}
	if h > 720 {
		return 720
	}
	return h
}

func DefaultAppSettings(dataDir string) AppSettings {
	singleDef := runtime.GOOS == "android" || runtime.GOOS == "ios"
	return AppSettings{
		KotConfigPath:           filepath.Join(dataDir, "client.yaml"),
		AutoStartCore:           false,
		DelayTestURL:            "http://cp.cloudflare.com/generate_204",
		NodeGroups:              map[string]string{},
		DisabledNodes:           map[string]bool{},
		SingleActiveMode:        &singleDef,
		RuleCatalogVersion:      currentRuleCatalogVersion,
		RuleSubscriptions:       DefaultRuleSubscriptions(),
		AutoUpdateRules:         boolPtr(true),
		RuleUpdateIntervalHours: 24,
		AndroidProxyMode:  "vpn",
		AndroidUseRoot:    false,
		AndroidPerAppMode: "all",
		AndroidBypassLAN:  true,
		AndroidVPNMTU:     1500,
		AndroidDNS:        "223.5.5.5,119.29.29.29",
		AutoCheckUpdate:   boolPtr(true),
		AutoUpdate:        boolPtr(true),
		IncludePrerelease: boolPtr(strings.Contains(version, "-") || strings.HasPrefix(strings.TrimPrefix(version, "v"), "0.")),
	}
}

func (s *AppSettings) Normalize(dataDir string) {
	def := DefaultAppSettings(dataDir)
	if strings.TrimSpace(s.KotConfigPath) == "" {
		s.KotConfigPath = def.KotConfigPath
	}
	if strings.TrimSpace(s.DelayTestURL) == "" {
		s.DelayTestURL = def.DelayTestURL
	}
	if s.NodeGroups == nil {
		s.NodeGroups = map[string]string{}
	}
	if s.DisabledNodes == nil {
		s.DisabledNodes = map[string]bool{}
	}
	if s.SingleActiveMode == nil {
		v := runtime.GOOS == "android" || runtime.GOOS == "ios"
		s.SingleActiveMode = &v
	}
	if s.RuleSubscriptions == nil {
		s.RuleSubscriptions = DefaultRuleSubscriptions()
		s.RuleCatalogVersion = currentRuleCatalogVersion
	} else if s.RuleCatalogVersion < currentRuleCatalogVersion {
		s.RuleSubscriptions = mergeDefaultRuleCatalog(s.RuleSubscriptions)
		s.RuleCatalogVersion = currentRuleCatalogVersion
	}
	if s.AutoUpdateRules == nil {
		s.AutoUpdateRules = boolPtr(true)
	}
	s.RuleUpdateIntervalHours = s.EffectiveRuleUpdateIntervalHours()
	switch s.AndroidProxyMode {
	case "vpn", "proxy":
	default:
		s.AndroidProxyMode = "vpn"
	}
	switch s.AndroidPerAppMode {
	case "all", "allow", "bypass":
	default:
		s.AndroidPerAppMode = "all"
	}
	if s.AndroidVPNMTU < 1280 || s.AndroidVPNMTU > 9000 {
		s.AndroidVPNMTU = 1500
	}
	if strings.TrimSpace(s.AndroidDNS) == "" {
		s.AndroidDNS = def.AndroidDNS
	}
	if s.AutoCheckUpdate == nil {
		s.AutoCheckUpdate = boolPtr(true)
	}
	if s.AutoUpdate == nil {
		s.AutoUpdate = boolPtr(true)
	}
	if s.IncludePrerelease == nil {
		v := strings.Contains(version, "-") || strings.HasPrefix(strings.TrimPrefix(version, "v"), "0.")
		s.IncludePrerelease = &v
	}
	s.IgnoredVersion = strings.TrimSpace(s.IgnoredVersion)
	s.UpdateMirrorURL = strings.TrimSpace(s.UpdateMirrorURL)
}

func LoadAppSettings(dataDir string) (AppSettings, error) {
	path := filepath.Join(dataDir, "app.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultAppSettings(dataDir), nil
		}
		return AppSettings{}, err
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var s AppSettings
	if err := json.Unmarshal(data, &s); err != nil {
		return DefaultAppSettings(dataDir), nil
	}
	s.Normalize(dataDir)
	return s, nil
}

func SaveAppSettings(dataDir string, s AppSettings) error {
	s.Normalize(dataDir)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, "app.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	MatchParentDirOwnership(tmp)
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	MatchParentDirOwnership(path)
	return nil
}

func DefaultKotConfig() KotConfig {
	return KotConfig{
		Mode:               "client",
		Cipher:             DefaultCipher,
		Transport:          "auto",
		VerifyChecksum:     boolPtr(true),
		KeepaliveInterval:  "20s",
		DNSRefreshInterval: "60s",
		ConnNum:            1,
		StripeConns:        0, // auto
		Datagram: DatagramConfig{
			Enabled: boolPtr(true),
			FEC:     "auto",
		},
		DropWindow: DropWindowConfig{Enabled: boolPtr(true)},
		TLS: TLSConfig{
			Enabled:     true,
			SNI:         DefaultTLSSNI,
			ALPN:        []string{"h2", "http/1.1"},
			Fingerprint: DefaultTLSFingerprint,
		},
		KCP: KCPOptions{
			Mode:             DefaultKCPMode,
			MTU:              DefaultKCPMTU,
			DataShards:       DefaultDataShards,
			ParityShards:     DefaultParityShards,
			AutoFEC:          boolPtr(true),
			AutoTune:         boolPtr(true),
			BandwidthMbps:    0,
			MaxBandwidthMbps: 1000,
			BrutalMaxLoss:    0.50,
			BrutalBurstKB:    48,
		},
		Mixed: MixedConfig{
			Listen: DefaultMixedListen,
		},
		DNS: DNSConfig{
			Enabled:      boolPtr(true),
			Listen:       DefaultDNSListen,
			FakeIP:       boolPtr(runtime.GOOS == "android" || runtime.GOOS == "ios"),
			FakeIPRange:  "198.18.0.0/15",
			Direct:       []string{"223.5.5.5:53", "119.29.29.29:53"},
			Proxy:        []string{"https://1.1.1.1/dns-query", "8.8.8.8:53"},
			CacheSize:    4096,
		},
		Routing: RoutingConfig{
			Mode:          "rule",
			Sniff:         boolPtr(true),
			Balancer:      "auto",
			BuiltinRules:  boolPtr(true),
			DirectDomains: []string{"cn"},
			RuleSets:      []RuleSetConfig{},
			Rules:         []string{},
		},
		ClashProvider: ClashProviderConfig{
			Listen:     DefaultProviderListen,
			PublicHost: "127.0.0.1",
		},
		Endpoints: []EndpointConfig{},
	}
}

func (c *KotConfig) Normalize() {
	c.Mode = "client"
	c.Cipher = strings.ToLower(strings.TrimSpace(c.Cipher))
	if c.Cipher == "" {
		c.Cipher = DefaultCipher
	}
	c.Transport = strings.ToLower(strings.TrimSpace(c.Transport))
	if c.Transport == "" {
		c.Transport = "auto"
	}
	c.Interface = strings.TrimSpace(c.Interface)
	c.OutboundInterface = strings.TrimSpace(c.OutboundInterface)
	c.LocalIP = strings.TrimSpace(c.LocalIP)
	c.GatewayMAC = strings.TrimSpace(c.GatewayMAC)
	if c.VerifyChecksum == nil {
		c.VerifyChecksum = boolPtr(true)
	}
	if strings.TrimSpace(c.KeepaliveInterval) == "" {
		c.KeepaliveInterval = "20s"
	}
	if strings.TrimSpace(c.DNSRefreshInterval) == "" {
		c.DNSRefreshInterval = "60s"
	}
	if c.ConnNum <= 0 {
		c.ConnNum = 1
	}
	c.TLS.SNI = strings.TrimSpace(c.TLS.SNI)
	if c.TLS.SNI == "" {
		c.TLS.SNI = DefaultTLSSNI
	}
	if len(c.TLS.ALPN) == 0 {
		c.TLS.ALPN = []string{"h2", "http/1.1"}
	}
	c.TLS.Fingerprint = strings.ToLower(strings.TrimSpace(c.TLS.Fingerprint))
	if c.TLS.Fingerprint == "" {
		c.TLS.Fingerprint = DefaultTLSFingerprint
	}
	c.KCP.Mode = strings.ToLower(strings.TrimSpace(c.KCP.Mode))
	if c.KCP.Mode == "" {
		c.KCP.Mode = DefaultKCPMode
	}
	if c.KCP.MTU == 0 {
		c.KCP.MTU = DefaultKCPMTU
	}
	if c.KCP.AutoTune == nil {
		c.KCP.AutoTune = boolPtr(true)
	}
	if c.KCP.AutoFEC == nil {
		c.KCP.AutoFEC = boolPtr(true)
	}
	if c.KCP.DataShards == 0 && c.KCP.ParityShards == 0 && *c.KCP.AutoFEC {
		c.KCP.DataShards = DefaultDataShards
		c.KCP.ParityShards = DefaultParityShards
	}
	if c.KCP.BrutalMaxLoss == 0 {
		c.KCP.BrutalMaxLoss = 0.50
	}
	if c.KCP.BrutalBurstKB == 0 {
		c.KCP.BrutalBurstKB = 48
	}
	c.Mixed.Listen = strings.TrimSpace(c.Mixed.Listen)
	if c.Mixed.Listen == "" && !c.TUN.Enabled && !c.TProxy.Enabled {
		c.Mixed.Listen = DefaultMixedListen
	}
	c.Routing.Mode = strings.ToLower(strings.TrimSpace(c.Routing.Mode))
	if c.Routing.Mode == "" {
		c.Routing.Mode = "rule"
	}
	c.Routing.Balancer = strings.ToLower(strings.TrimSpace(c.Routing.Balancer))
	if c.Routing.Balancer == "" {
		c.Routing.Balancer = "auto"
	}
	if c.Routing.Sniff == nil {
		c.Routing.Sniff = boolPtr(true)
	}
	if c.Routing.BuiltinRules == nil {
		c.Routing.BuiltinRules = boolPtr(true)
	}
	if c.Routing.Rules == nil {
		c.Routing.Rules = []string{}
	}
	if c.Routing.RuleSets == nil {
		c.Routing.RuleSets = []RuleSetConfig{}
	}
	if c.ClashProvider.Listen == "" {
		c.ClashProvider.Listen = DefaultProviderListen
	}
	if c.ClashProvider.PublicHost == "" {
		c.ClashProvider.PublicHost = "127.0.0.1"
	}
	if c.Datagram.FEC == "" {
		c.Datagram.FEC = "auto"
	}
	normalizeCFConfig(&c.XHTTP.CFDynamic)
	if c.Endpoints == nil {
		c.Endpoints = []EndpointConfig{}
	}
	for i := range c.Endpoints {
		ep := &c.Endpoints[i]
		ep.Name = strings.TrimSpace(ep.Name)
		ep.ServerAddr = strings.TrimSpace(ep.ServerAddr)
		ep.PSK = strings.TrimSpace(ep.PSK)
		ep.Cipher = strings.ToLower(strings.TrimSpace(ep.Cipher))
		ep.Transport = strings.ToLower(strings.TrimSpace(ep.Transport))
		if ep.TLS != nil {
			ep.TLS.SNI = strings.TrimSpace(ep.TLS.SNI)
			ep.TLS.Fingerprint = strings.ToLower(strings.TrimSpace(ep.TLS.Fingerprint))
		}
		if ep.KCP != nil {
			ep.KCP.Mode = strings.ToLower(strings.TrimSpace(ep.KCP.Mode))
		}
		if ep.XHTTP != nil {
			normalizeCFConfig(&ep.XHTTP.CFDynamic)
		}
	}
}

func validateTransportName(t string, allowEmpty bool) error {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "auto", "faketcp", "udp", "xhttp":
		return nil
	case "":
		if allowEmpty {
			return nil
		}
	}
	return fmt.Errorf("不支持的传输模式 %q（可选 auto / faketcp / udp / xhttp）", t)
}

func validateCipher(c string) error {
	switch c {
	case "auto", "aes-128-gcm", "aes-256-gcm", "chacha20-poly1305":
		return nil
	default:
		return fmt.Errorf("不支持的加密算法 %q", c)
	}
}

func validateFingerprint(fp string) error {
	switch fp {
	case "chrome", "firefox", "safari":
		return nil
	default:
		return fmt.Errorf("不支持的 TLS 指纹 %q", fp)
	}
}

func validateKCPMode(m string) error {
	switch m {
	case "brutal", "fast3", "fast2", "fast", "normal":
		return nil
	default:
		return fmt.Errorf("不支持的 KCP 模式 %q", m)
	}
}

func validateKCPOptions(k KCPOptions, tlsEnabled bool, tunnelIP netip.Addr, allowZero bool) error {
	if k.Mode != "" || !allowZero {
		if err := validateKCPMode(k.Mode); err != nil {
			return err
		}
	}
	if k.BandwidthMbps < 0 || k.BandwidthMbps > 10000 {
		return fmt.Errorf("kcp.bandwidth_mbps %d 超出范围 [0, 10000]", k.BandwidthMbps)
	}
	if k.MaxBandwidthMbps < 0 || k.MaxBandwidthMbps > 10000 {
		return fmt.Errorf("kcp.max_bandwidth_mbps %d 超出范围 [0, 10000]", k.MaxBandwidthMbps)
	}
	if k.MaxDownBandwidthMbps < 0 || k.MaxDownBandwidthMbps > 10000 {
		return fmt.Errorf("kcp.max_down_bandwidth_mbps %d 超出范围 [0, 10000]", k.MaxDownBandwidthMbps)
	}
	if k.MaxUpBandwidthMbps < 0 || k.MaxUpBandwidthMbps > 10000 {
		return fmt.Errorf("kcp.max_up_bandwidth_mbps %d 超出范围 [0, 10000]", k.MaxUpBandwidthMbps)
	}
	if k.BrutalMaxLoss < 0 || k.BrutalMaxLoss > 0.80 {
		return fmt.Errorf("kcp.brutal_max_loss %.2f 超出范围 [0, 0.80]", k.BrutalMaxLoss)
	}
	if k.BrutalBurstKB < 0 || k.BrutalBurstKB > 4096 {
		return fmt.Errorf("kcp.brutal_burst_kb %d 超出范围 [0, 4096]", k.BrutalBurstKB)
	}
	if k.DataShards < 0 || k.ParityShards < 0 {
		return errors.New("kcp.data_shards 与 kcp.parity_shards 不能为负数")
	}
	if (k.DataShards == 0) != (k.ParityShards == 0) {
		return errors.New("kcp.data_shards 与 kcp.parity_shards 必须同时为 0 或同时大于 0")
	}
	if k.MTU != 0 || !allowZero {
		maxMTU := MaxPlaintextMTU
		if tunnelIP.IsValid() && tunnelIP.Is6() {
			maxMTU = MaxPlaintextMTUV6
		}
		if tlsEnabled {
			maxMTU -= TLSExtraOverhead
		}
		if k.DataShards > 0 {
			maxMTU -= FECHeaderOverhead
		}
		if k.MTU < MinKCPMTU || k.MTU > maxMTU {
			return fmt.Errorf("kcp.mtu %d 超出范围 [%d, %d]", k.MTU, MinKCPMTU, maxMTU)
		}
	}
	return nil
}

func (c *KotConfig) Validate(requireEndpoints bool) error {
	if err := validateCipher(c.Cipher); err != nil {
		return err
	}
	if err := validateTransportName(c.Transport, true); err != nil {
		return err
	}
	if c.StripeConns < 0 || c.StripeConns > 8 {
		return fmt.Errorf("stripe_conns %d 超出范围 [0, 8]", c.StripeConns)
	}
	if err := validateFingerprint(c.TLS.Fingerprint); err != nil {
		return err
	}
	if c.TLS.Enabled && (len(c.TLS.SNI) == 0 || len(c.TLS.SNI) > 253) {
		return fmt.Errorf("无效的 tls.sni %q", c.TLS.SNI)
	}
	if err := validateKCPOptions(c.KCP, c.TLS.Enabled, netip.Addr{}, false); err != nil {
		return err
	}
	switch c.Routing.Mode {
	case "", "rule", "global", "direct":
	default:
		return fmt.Errorf("不支持的 routing.mode %q", c.Routing.Mode)
	}
	switch c.Routing.Balancer {
	case "", "auto", "fallback", "round-robin":
	default:
		return fmt.Errorf("不支持的 routing.balancer %q", c.Routing.Balancer)
	}
	switch c.Datagram.FEC {
	case "", "auto", "on", "off":
	default:
		return fmt.Errorf("不支持的 datagram.fec %q", c.Datagram.FEC)
	}
	if c.XHTTP.Path != "" && !strings.HasPrefix(c.XHTTP.Path, "/") {
		return fmt.Errorf("xhttp.path %q 必须以 / 开头", c.XHTTP.Path)
	}
	if c.XHTTP.Proxy != "" {
		u, err := url.Parse(c.XHTTP.Proxy)
		if err != nil || u.Host == "" {
			return fmt.Errorf("xhttp.proxy %q 不是合法 URL", c.XHTTP.Proxy)
		}
	}
	if err := validateCFDynamicConfig(c.XHTTP.CFDynamic); err != nil {
		return err
	}
	if c.Mixed.Listen != "" {
		if _, _, err := net.SplitHostPort(c.Mixed.Listen); err != nil {
			return fmt.Errorf("mixed.listen %q 无效: %w", c.Mixed.Listen, err)
		}
	}
	if (c.Mixed.Username == "") != (c.Mixed.Password == "") {
		return errors.New("mixed.username 和 mixed.password 必须同时填写或同时留空")
	}
	if c.DNS.Listen != "" {
		if _, _, err := net.SplitHostPort(c.DNS.Listen); err != nil {
			return fmt.Errorf("dns.listen %q 无效: %w", c.DNS.Listen, err)
		}
	}
	if c.ClashProvider.Listen != "" {
		if _, _, err := net.SplitHostPort(c.ClashProvider.Listen); err != nil {
			return fmt.Errorf("clash_provider.listen %q 无效: %w", c.ClashProvider.Listen, err)
		}
	}
	for _, list := range [][]string{c.Routing.DirectCIDRs, c.Routing.ProxyCIDRs, c.Routing.BlockCIDRs, c.TUN.ExcludedCIDRs} {
		for _, cidr := range list {
			if _, err := netip.ParsePrefix(strings.TrimSpace(cidr)); err != nil {
				return fmt.Errorf("无效 CIDR %q: %w", cidr, err)
			}
		}
	}
	if requireEndpoints && len(c.Endpoints) == 0 {
		return errors.New("请至少添加一个 kot 节点")
	}
	seenName := make(map[string]bool)
	seenPort := make(map[string]string)
	if c.ClashProvider.Listen != "" {
		seenPort[c.ClashProvider.Listen] = "clash_provider"
	}
	if c.Mixed.Listen != "" {
		seenPort[c.Mixed.Listen] = "mixed"
	}
	if c.DNS.Listen != "" && (c.DNS.Enabled == nil || *c.DNS.Enabled) {
		seenPort[c.DNS.Listen] = "dns"
	}
	for i, ep := range c.Endpoints {
		name := strings.TrimSpace(ep.Name)
		if name == "" {
			return fmt.Errorf("第 %d 个节点名称不能为空", i+1)
		}
		if seenName[name] {
			return fmt.Errorf("节点名称 %q 重复", name)
		}
		seenName[name] = true
		_, _, ip, err := ParseServerHost(ep.ServerAddr)
		if err != nil {
			return fmt.Errorf("节点 %q 服务器地址无效: %w", name, err)
		}
		if strings.TrimSpace(c.PSK) == "" && strings.TrimSpace(ep.PSK) == "" {
			return fmt.Errorf("节点 %q 缺少 PSK（请填写全局 PSK 或节点独立 PSK）", name)
		}
		if ep.Transport != "" {
			if err := validateTransportName(ep.Transport, true); err != nil {
				return fmt.Errorf("节点 %q: %w", name, err)
			}
		}
		if ep.Cipher != "" {
			if err := validateCipher(ep.Cipher); err != nil {
				return fmt.Errorf("节点 %q: %w", name, err)
			}
		}
		if ep.StripeConns != nil && (*ep.StripeConns < 0 || *ep.StripeConns > 8) {
			return fmt.Errorf("节点 %q stripe_conns %d 超出范围 [0, 8]", name, *ep.StripeConns)
		}
		effTLS := c.TLS.Enabled
		if ep.TLS != nil {
			effTLS = ep.TLS.Enabled
			if ep.TLS.Fingerprint != "" {
				if err := validateFingerprint(ep.TLS.Fingerprint); err != nil {
					return fmt.Errorf("节点 %q: %w", name, err)
				}
			}
		}
		if ep.KCP != nil {
			if err := validateKCPOptions(*ep.KCP, effTLS, ip, true); err != nil {
				return fmt.Errorf("节点 %q: %w", name, err)
			}
		}
		if ep.XHTTP != nil {
			if ep.XHTTP.Path != "" && !strings.HasPrefix(ep.XHTTP.Path, "/") {
				return fmt.Errorf("节点 %q xhttp.path %q 必须以 / 开头", name, ep.XHTTP.Path)
			}
			if err := validateCFDynamicConfig(ep.XHTTP.CFDynamic); err != nil {
				return fmt.Errorf("节点 %q: %w", name, err)
			}
		}
		for _, pr := range ep.ServerPorts {
			if err := ValidatePortRangeToken(pr); err != nil {
				return fmt.Errorf("节点 %q server_ports %q 无效: %w", name, pr, err)
			}
		}
		checkListen := func(label, addr string) error {
			addr = strings.TrimSpace(addr)
			if addr == "" {
				return nil
			}
			if _, _, err := net.SplitHostPort(addr); err != nil {
				return fmt.Errorf("节点 %q %s 监听地址无效: %w", name, label, err)
			}
			if prev, dup := seenPort[addr]; dup {
				return fmt.Errorf("本地监听地址 %q 冲突（%s 与 %s）", addr, prev, name)
			}
			seenPort[addr] = name
			return nil
		}
		if ep.VLESS != nil {
			if err := checkListen("VLESS", ep.VLESS.Listen); err != nil {
				return err
			}
		}
		if ep.HTTP != nil {
			if err := checkListen("HTTP", ep.HTTP.Listen); err != nil {
				return err
			}
		}
		if ep.SOCKS5 != nil {
			if err := checkListen("SOCKS5", ep.SOCKS5.Listen); err != nil {
				return err
			}
		}
		if ep.Forward != nil {
			if err := checkListen("Forward", ep.Forward.Listen); err != nil {
				return err
			}
		}
	}
	return nil
}

func isValidHTTPHeaderName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_') {
			return false
		}
	}
	return true
}

func validateCFDomainName(raw string) error {
	domain := NormalizeWildcardDomain(raw)
	if len(domain) > 237 {
		return fmt.Errorf("泛域名 %q 超出最大长度 237", raw)
	}
	if strings.ContainsAny(domain, " \t\r\n/:*@?#") || !strings.Contains(domain, ".") {
		return fmt.Errorf("无效泛域名 %q（请填根域名或子域，如 example.com）", raw)
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 {
			return fmt.Errorf("泛域名 %q 标签长度无效", raw)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("泛域名 %q 标签不能以 '-' 开头或结尾", raw)
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
				return fmt.Errorf("泛域名 %q 含非法字符 %q", raw, ch)
			}
		}
	}
	return nil
}

func validateCFDynamicFields(hostFormat, authHeader string, preferredIPs []string) error {
	switch strings.ToLower(strings.TrimSpace(hostFormat)) {
	case "", "masked", "dashed":
	default:
		return fmt.Errorf("不支持的 host_format %q（可选 masked / dashed）", hostFormat)
	}
	if h := strings.TrimSpace(authHeader); h != "" && !isValidHTTPHeaderName(h) {
		return fmt.Errorf("无效的 auth_header %q（仅允许 [A-Za-z0-9-_]）", authHeader)
	}
	for _, raw := range preferredIPs {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if _, _, _, err := ParseServerHost(entry); err != nil {
			return fmt.Errorf("无效的优选 CF 域名/IP %q: %w", raw, err)
		}
	}
	return nil
}

func validateCFDynamicConfig(cf XHTTPCloudflareConfig) error {
	if err := validateCFDynamicFields(cf.HostFormat, cf.AuthHeader, cf.PreferredIPs); err != nil {
		return err
	}
	if d := NormalizeWildcardDomain(cf.Domain); d != "" {
		if err := validateCFDomainName(cf.Domain); err != nil {
			return err
		}
	}
	for _, item := range cf.Domains {
		if err := validateCFDynamicFields(item.HostFormat, item.AuthHeader, item.PreferredIPs); err != nil {
			return err
		}
		if err := validateCFDomainName(item.Domain); err != nil {
			return err
		}
	}
	if !cf.IsEnabled() {
		return nil
	}
	resolved := cf.ResolvedDomains()
	if len(resolved) == 0 {
		return errors.New("启用 Cloudflare 动态回源时必须配置至少一个泛域名（domain 或 domains）")
	}
	for _, item := range resolved {
		if err := validateCFDomainName(item.Domain); err != nil {
			return err
		}
		if strings.TrimSpace(item.AuthToken) == "" {
			return fmt.Errorf("泛域名 %q 缺少 auth_token（HMAC 鉴权密钥）", item.Domain)
		}
	}
	return nil
}

func ValidatePortRangeToken(tok string) error {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return errors.New("empty port")
	}
	if a, b, ok := strings.Cut(tok, "-"); ok {
		lo, err1 := strconv.Atoi(strings.TrimSpace(a))
		hi, err2 := strconv.Atoi(strings.TrimSpace(b))
		if err1 != nil || err2 != nil || lo <= 0 || hi > 65535 || lo > hi {
			return fmt.Errorf("invalid range %q", tok)
		}
		return nil
	}
	p, err := strconv.Atoi(tok)
	if err != nil || p <= 0 || p > 65535 {
		return fmt.Errorf("invalid port %q", tok)
	}
	return nil
}

func ParseServerHost(addr string) (host string, port uint16, ip netip.Addr, err error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", 0, netip.Addr{}, errors.New("empty server_addr")
	}
	if parsed, perr := netip.ParseAddr(addr); perr == nil {
		if parsed.Zone() != "" {
			return "", 0, netip.Addr{}, fmt.Errorf("address %q must not contain an IPv6 zone", addr)
		}
		parsed = parsed.Unmap()
		return parsed.String(), 443, parsed, nil
	}
	if strings.HasPrefix(addr, "[") && strings.HasSuffix(addr, "]") {
		parsed, perr := netip.ParseAddr(addr[1 : len(addr)-1])
		if perr != nil || !parsed.Is6() || parsed.Zone() != "" {
			return "", 0, netip.Addr{}, fmt.Errorf("invalid bracketed IPv6 %q", addr)
		}
		parsed = parsed.Unmap()
		return parsed.String(), 443, parsed, nil
	}
	if h, ps, serr := net.SplitHostPort(addr); serr == nil {
		if h == "" {
			return "", 0, netip.Addr{}, fmt.Errorf("host is required in %q", addr)
		}
		pn, cerr := strconv.Atoi(ps)
		if cerr != nil || pn <= 0 || pn > 65535 {
			return "", 0, netip.Addr{}, fmt.Errorf("invalid port %q", ps)
		}
		if parsed, perr := netip.ParseAddr(h); perr == nil {
			parsed = parsed.Unmap()
			return parsed.String(), uint16(pn), parsed, nil
		}
		return h, uint16(pn), netip.Addr{}, nil
	} else if strings.Contains(addr, ":") {
		return "", 0, netip.Addr{}, fmt.Errorf("invalid host:port %q: %w", addr, serr)
	}
	return addr, 443, netip.Addr{}, nil
}

func LoadKotConfig(path string) (KotConfig, string, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			def := DefaultKotConfig()
			yml, _ := yaml.Marshal(&def)
			return def, string(yml), false, nil
		}
		return KotConfig{}, "", false, err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var cfg KotConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return DefaultKotConfig(), string(raw), true, err
	}
	cfg.Normalize()
	return cfg, string(raw), true, nil
}

func SaveKotConfig(path string, cfg KotConfig) ([]byte, error) {
	cfg.Normalize()
	if err := cfg.Validate(false); err != nil {
		return nil, err
	}
	data, err := yaml.Marshal(&cfg)
	if err != nil {
		return nil, err
	}
	if err := AtomicWriteWithBackup(path, data); err != nil {
		return nil, err
	}
	return data, nil
}

func AtomicWriteWithBackup(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if existing, err := os.ReadFile(path); err == nil {
		bak := fmt.Sprintf("%s.bak.%s", path, time.Now().Format("20060102150405"))
		if err := os.WriteFile(bak, existing, 0o600); err == nil {
			MatchParentDirOwnership(bak)
		}
		matches, _ := filepath.Glob(path + ".bak.*")
		sort.Sort(sort.Reverse(sort.StringSlice(matches)))
		for _, old := range matches[min(5, len(matches)):] {
			_ = os.Remove(old)
		}
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	MatchParentDirOwnership(tmp)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	MatchParentDirOwnership(path)
	return nil
}

func GenerateUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func GenerateHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func UsedPorts(cfg *KotConfig) map[int]bool {
	used := make(map[int]bool)
	add := func(addr string) {
		if _, p, err := net.SplitHostPort(addr); err == nil {
			if n, cerr := strconv.Atoi(p); cerr == nil && n > 0 {
				used[n] = true
			}
		}
	}
	add(cfg.Mixed.Listen)
	add(cfg.DNS.Listen)
	add(cfg.ClashProvider.Listen)
	for _, ep := range cfg.Endpoints {
		if ep.VLESS != nil {
			add(ep.VLESS.Listen)
		}
		if ep.HTTP != nil {
			add(ep.HTTP.Listen)
		}
		if ep.SOCKS5 != nil {
			add(ep.SOCKS5.Listen)
		}
		if ep.Forward != nil {
			add(ep.Forward.Listen)
		}
	}
	return used
}

func NextFreePort(used map[int]bool, start int) int {
	for p := start; p <= 65535; p++ {
		if !used[p] {
			used[p] = true
			return p
		}
	}
	return start
}
