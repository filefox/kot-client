package main

import (
	"net"
	"sort"
	"strings"
)

type NetInterface struct {
	Name  string   `json:"name"`
	MAC   string   `json:"mac,omitempty"`
	Addrs []string `json:"addrs,omitempty"`
}

func ListNetworkInterfaces() []NetInterface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []NetInterface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		rawAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		var addrs []string
		for _, a := range rawAddrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil || ipNet.IP.IsLoopback() || ipNet.IP.IsLinkLocalUnicast() {
				continue
			}
			addrs = append(addrs, ipNet.IP.String())
		}
		if len(addrs) == 0 && len(iface.HardwareAddr) == 0 {
			continue
		}
		out = append(out, NetInterface{
			Name:  iface.Name,
			MAC:   strings.ToLower(iface.HardwareAddr.String()),
			Addrs: addrs,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}
