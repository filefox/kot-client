//go:build android || (linux && !cgo)

package main

import (
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	androidDNSMu      sync.RWMutex
	androidDNSIdx     atomic.Uint32
	androidDNSServers = []string{"223.5.5.5:53", "119.29.29.29:53", "8.8.8.8:53", "1.1.1.1:53"}
)

func setAndroidDNSServers(raw string) {
	var parsed []string
	for _, p := range strings.Split(raw, ",") {
		addr := strings.TrimSpace(p)
		if addr == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(addr, "53")
		}
		parsed = append(parsed, addr)
	}
	if len(parsed) == 0 {
		return
	}
	androidDNSMu.Lock()
	androidDNSServers = parsed
	androidDNSMu.Unlock()
}

func getAndroidDNSServers() []string {
	androidDNSMu.RLock()
	defer androidDNSMu.RUnlock()
	return androidDNSServers
}

func hasResolvConf() bool {
	b, err := os.ReadFile("/etc/resolv.conf")
	if err != nil {
		return false
	}
	return strings.Contains(string(b), "nameserver")
}

func init() {
	// Android has no /etc/resolv.conf; pure-Go (CGO_ENABLED=0) builds would
	// otherwise send every DNS lookup (e.g. cf-probe saas.sin.fan, GitHub rules)
	// to 127.0.0.1:53 and time out.
	if hasResolvConf() {
		return
	}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			servers := getAndroidDNSServers()
			idx := int(androidDNSIdx.Add(1)-1) % len(servers)
			proto := "udp"
			if strings.HasPrefix(network, "tcp") {
				proto = "tcp"
			}
			d := net.Dialer{Timeout: 2 * time.Second}
			return d.DialContext(ctx, proto, servers[idx])
		},
	}
}
