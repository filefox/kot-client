//go:build windows

package main

import (
	"strings"
	"testing"
	"unsafe"
)

func TestShellExecuteInfoWLayoutAndParams(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 && unsafe.Sizeof(shellExecuteInfoW{}) != 112 {
		t.Fatalf("SHELLEXECUTEINFOW size on amd64 = %d, want 112", unsafe.Sizeof(shellExecuteInfoW{}))
	}
	got := buildElevatedWindowsParams([]string{"-listen", "127.0.0.1:18082", "-kot-bin", `C:\Program Files\kot\kot.exe`, "-no-elevate"})
	want := `-listen 127.0.0.1:18082 -kot-bin "C:\Program Files\kot\kot.exe" -no-elevate`
	if got != want {
		t.Fatalf("buildElevatedWindowsParams() = %q, want %q", got, want)
	}
	batch := buildFirewallCleanupNetshBatch()
	for _, sub := range []string{
		"advfirewall firewall delete rule name=kot-in\n",
		"advfirewall firewall delete rule name=kot-out\n",
		"advfirewall firewall delete rule name=kcp-over-tcp-in\n",
		"advfirewall firewall delete rule name=kcp-over-tcp-out\n",
		"bye\n",
	} {
		if !strings.Contains(batch, sub) {
			t.Fatalf("netsh cleanup batch missing %q: %q", sub, batch)
		}
	}
}
