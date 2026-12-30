package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ParseKotURI decodes a kot://<psk>@host:port?...#name share link into an EndpointConfig.
func ParseKotURI(raw string) (EndpointConfig, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return EndpointConfig{}, errors.New("kot:// URI 不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return EndpointConfig{}, fmt.Errorf("解析 URI 失败: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "kot") {
		return EndpointConfig{}, fmt.Errorf("不支持的协议 %q，需要 kot://", u.Scheme)
	}
	if u.User == nil {
		return EndpointConfig{}, errors.New("URI 缺少 PSK (格式: kot://<psk>@host:port)")
	}
	psk := u.User.Username()
	if pass, hasPass := u.User.Password(); hasPass {
		psk = psk + ":" + pass
	}
	if strings.TrimSpace(psk) == "" {
		return EndpointConfig{}, errors.New("URI PSK 不能为空")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return EndpointConfig{}, errors.New("URI 缺少服务器地址")
	}
	port := uint16(443)
	if ps := u.Port(); ps != "" {
		n, cerr := strconv.Atoi(ps)
		if cerr != nil || n <= 0 || n > 65535 {
			return EndpointConfig{}, fmt.Errorf("无效端口 %q", ps)
		}
		port = uint16(n)
	}
	q := u.Query()
	name := strings.TrimSpace(u.Fragment)
	if name == "" {
		name = host
	}
	ep := EndpointConfig{
		Name:       name,
		ServerAddr: net.JoinHostPort(host, strconv.Itoa(int(port))),
		PSK:        psk,
		Cipher:     strings.ToLower(strings.TrimSpace(q.Get("cipher"))),
		Transport:  strings.ToLower(strings.TrimSpace(q.Get("tx"))),
	}
	if ep.Transport == "" {
		ep.Transport = strings.ToLower(strings.TrimSpace(q.Get("transport")))
	}
	if q.Has("ports") {
		for _, tok := range strings.Split(q.Get("ports"), ",") {
			tok = strings.TrimSpace(tok)
			if tok != "" {
				ep.ServerPorts = append(ep.ServerPorts, tok)
			}
		}
	}
	if q.Has("tls") || q.Get("sni") != "" || q.Get("fp") != "" || q.Get("alpn") != "" {
		enabled := true
		if q.Has("tls") {
			v := strings.ToLower(strings.TrimSpace(q.Get("tls")))
			enabled = v == "1" || v == "true" || v == "yes" || v == "on"
		}
		tlsCfg := &TLSConfig{
			Enabled:     enabled,
			SNI:         strings.TrimSpace(q.Get("sni")),
			Fingerprint: strings.ToLower(strings.TrimSpace(q.Get("fp"))),
		}
		if q.Has("alpn") {
			for _, tok := range strings.Split(q.Get("alpn"), ",") {
				if tok = strings.TrimSpace(tok); tok != "" {
					tlsCfg.ALPN = append(tlsCfg.ALPN, tok)
				}
			}
		}
		ep.TLS = tlsCfg
	}
	if q.Has("stripe") {
		sv := strings.ToLower(strings.TrimSpace(q.Get("stripe")))
		var sc StripeConns
		if sv == "" || sv == "auto" {
			sc = 0
		} else if n, cerr := strconv.Atoi(sv); cerr == nil && n >= 0 && n <= 8 {
			sc = StripeConns(n)
		}
		ep.StripeConns = &sc
	}
	if q.Has("obfs") {
		ep.UDP = &UDPTransportConfig{Obfuscate: strings.TrimSpace(q.Get("obfs"))}
	}
	if q.Has("xpath") {
		ep.XHTTP = &XHTTPTransportConf{Path: strings.TrimSpace(q.Get("xpath"))}
	}
	if q.Has("dgram") {
		v := strings.ToLower(strings.TrimSpace(q.Get("dgram")))
		en := v == "1" || v == "true" || v == "yes" || v == "on"
		ep.Datagram = &DatagramConfig{Enabled: &en}
	}
	if q.Has("hop") {
		hv := strings.ToLower(strings.TrimSpace(q.Get("hop")))
		if hv == "off" || hv == "false" || hv == "0" || hv == "no" {
			f := false
			ep.PortHop = &PortHopConfig{Enabled: &f}
		} else if lo, hi, ok := strings.Cut(hv, "-"); ok {
			t := true
			ep.PortHop = &PortHopConfig{Enabled: &t, MinInterval: strings.TrimSpace(lo), MaxInterval: strings.TrimSpace(hi)}
		}
	}
	var kcp KCPOptions
	hasKCP := false
	if m := strings.ToLower(strings.TrimSpace(q.Get("mode"))); m != "" {
		kcp.Mode = m
		hasKCP = true
	}
	parseInt := func(k string) (int, bool) {
		if !q.Has(k) {
			return 0, false
		}
		n, cerr := strconv.Atoi(strings.TrimSpace(q.Get(k)))
		return n, cerr == nil
	}
	if n, ok := parseInt("mtu"); ok {
		kcp.MTU = n
		hasKCP = true
	}
	if n, ok := parseInt("bw"); ok {
		kcp.BandwidthMbps = n
		hasKCP = true
	}
	if n, ok := parseInt("max_bw"); ok {
		kcp.MaxBandwidthMbps = n
		hasKCP = true
	}
	if n, ok := parseInt("max_down"); ok {
		kcp.MaxDownBandwidthMbps = n
		hasKCP = true
	}
	if n, ok := parseInt("max_up"); ok {
		kcp.MaxUpBandwidthMbps = n
		hasKCP = true
	}
	if q.Has("fec") {
		if ds, ps, ok := strings.Cut(strings.TrimSpace(q.Get("fec")), "/"); ok {
			d, err1 := strconv.Atoi(strings.TrimSpace(ds))
			p, err2 := strconv.Atoi(strings.TrimSpace(ps))
			if err1 == nil && err2 == nil {
				kcp.DataShards = d
				kcp.ParityShards = p
				hasKCP = true
			}
		}
	}
	if q.Has("auto_fec") {
		v := strings.ToLower(strings.TrimSpace(q.Get("auto_fec")))
		b := v == "1" || v == "true" || v == "yes" || v == "on"
		kcp.AutoFEC = &b
		hasKCP = true
	}
	if q.Has("auto_tune") {
		v := strings.ToLower(strings.TrimSpace(q.Get("auto_tune")))
		b := v == "1" || v == "true" || v == "yes" || v == "on"
		kcp.AutoTune = &b
		hasKCP = true
	}
	if hasKCP {
		ep.KCP = &kcp
	}
	return ep, nil
}

// FormatKotURI exports an EndpointConfig (inheriting defaults from cfg) as a canonical kot:// URI.
func FormatKotURI(ep EndpointConfig, global KotConfig) (string, error) {
	host, port, _, err := ParseServerHost(ep.ServerAddr)
	if err != nil {
		return "", err
	}
	psk := ep.PSK
	if psk == "" {
		psk = global.PSK
	}
	if strings.TrimSpace(psk) == "" {
		return "", errors.New("缺少 PSK，无法生成 kot:// URI")
	}
	u := &url.URL{
		Scheme: "kot",
		User:   url.User(psk),
		Host:   net.JoinHostPort(host, strconv.Itoa(int(port))),
	}
	q := url.Values{}
	tx := ep.Transport
	if tx == "" {
		tx = global.Transport
	}
	if tx != "" && tx != "auto" {
		q.Set("tx", tx)
	}
	if len(ep.ServerPorts) > 0 {
		q.Set("ports", strings.Join(ep.ServerPorts, ","))
	}
	cipher := ep.Cipher
	if cipher == "" {
		cipher = global.Cipher
	}
	if cipher != "" && cipher != "auto" {
		q.Set("cipher", cipher)
	}
	effTLS := global.TLS
	if ep.TLS != nil {
		effTLS.Enabled = ep.TLS.Enabled
		if ep.TLS.SNI != "" {
			effTLS.SNI = ep.TLS.SNI
		}
		if ep.TLS.Fingerprint != "" {
			effTLS.Fingerprint = ep.TLS.Fingerprint
		}
	}
	if !effTLS.Enabled {
		q.Set("tls", "false")
	}
	if effTLS.SNI != "" && effTLS.SNI != DefaultTLSSNI {
		q.Set("sni", effTLS.SNI)
	}
	if effTLS.Fingerprint != "" && effTLS.Fingerprint != DefaultTLSFingerprint {
		q.Set("fp", effTLS.Fingerprint)
	}
	if ep.StripeConns != nil && *ep.StripeConns != 0 {
		q.Set("stripe", strconv.Itoa(int(*ep.StripeConns)))
	} else if ep.StripeConns == nil && global.StripeConns != 0 {
		q.Set("stripe", strconv.Itoa(int(global.StripeConns)))
	}
	if ep.KCP != nil {
		if ep.KCP.Mode != "" && ep.KCP.Mode != DefaultKCPMode {
			q.Set("mode", ep.KCP.Mode)
		}
		if ep.KCP.MTU > 0 && ep.KCP.MTU != DefaultKCPMTU {
			q.Set("mtu", strconv.Itoa(ep.KCP.MTU))
		}
		if ep.KCP.BandwidthMbps > 0 {
			q.Set("bw", strconv.Itoa(ep.KCP.BandwidthMbps))
		}
		if ep.KCP.MaxBandwidthMbps > 0 {
			q.Set("max_bw", strconv.Itoa(ep.KCP.MaxBandwidthMbps))
		}
		if ep.KCP.MaxDownBandwidthMbps > 0 {
			q.Set("max_down", strconv.Itoa(ep.KCP.MaxDownBandwidthMbps))
		}
		if ep.KCP.MaxUpBandwidthMbps > 0 {
			q.Set("max_up", strconv.Itoa(ep.KCP.MaxUpBandwidthMbps))
		}
	}
	if ep.XHTTP != nil && ep.XHTTP.Path != "" && ep.XHTTP.Path != DefaultXHTTPPath {
		q.Set("xpath", ep.XHTTP.Path)
	}
	if ep.UDP != nil && ep.UDP.Obfuscate != "" {
		q.Set("obfs", ep.UDP.Obfuscate)
	}
	if ep.Datagram != nil && ep.Datagram.Enabled != nil && !*ep.Datagram.Enabled {
		q.Set("dgram", "false")
	}
	if ep.PortHop != nil && ep.PortHop.Enabled != nil && !*ep.PortHop.Enabled {
		q.Set("hop", "off")
	}
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	}
	if strings.TrimSpace(ep.Name) != "" {
		u.Fragment = strings.TrimSpace(ep.Name)
	}
	return u.String(), nil
}
