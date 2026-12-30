//go:build !(android || (linux && !cgo))

package main

func setAndroidDNSServers(_ string) {}
