package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
)

var version = "v0.3.0"

func main() {
	dataDir := flag.String("data-dir", DefaultDataDir(), "kot-client data/config directory")
	listen := flag.String("listen", "127.0.0.1:18082", "local control HTTP API listen address")
	kotBin := flag.String("kot-bin", "", "explicit path to kot core binary (kot / kot.exe / libkot.so)")
	token := flag.String("token", "", "optional bearer/X-Kot-Token for control HTTP API")
	tunSock := flag.String("tun-sock", "", "optional Unix socket path for Android VpnService TUN fd bridge")
	tunMTU := flag.Int("tun-mtu", 1500, "MTU for Android gVisor TUN bridge")
	autoStart := flag.Bool("auto-start", false, "auto-start kot core when client.yaml has endpoints")
	flag.Parse()

	if *token == "" {
		*token = os.Getenv("KOT_CTL_TOKEN")
	}

	absDir, err := filepath.Abs(*dataDir)
	if err == nil {
		*dataDir = absDir
	}
	_ = os.MkdirAll(*dataDir, 0o755)

	logs := NewLogBuffer(1500)
	sup := NewSupervisor(*dataDir, logs)

	ds, _ := LoadAppSettings(*dataDir)
	setAndroidDNSServers(ds.AndroidDNS)
	if *kotBin != "" && ds.KotBinaryPath != *kotBin {
		ds.KotBinaryPath = *kotBin
		_ = SaveAppSettings(*dataDir, ds)
	}
	kc, _, exists, _ := LoadKotConfig(ds.KotConfigPath)
	if (runtime.GOOS == "android" || runtime.GOOS == "ios") && !ds.FakeIPMigrated {
		ds.FakeIPMigrated = true
		if exists && (kc.DNS.FakeIP == nil || !*kc.DNS.FakeIP) {
			kc.DNS.FakeIP = boolPtr(true)
			if _, serr := SaveKotConfig(ds.KotConfigPath, kc); serr == nil {
				logs.Add("kotctl", "enabled DNS FakeIP for faster mobile webpage opening")
			}
		}
		_ = SaveAppSettings(*dataDir, ds)
	}

	var tunBridge *TunBridge
	if *tunSock != "" {
		tunBridge = NewTunBridge(*tunSock, *tunMTU, kc.Mixed.Listen, logs)
	}

	verStr := fmt.Sprintf("kotctl %s (%s/%s)", version, runtime.GOOS, runtime.GOARCH)
	srv, err := NewControlServer(*dataDir, *listen, *token, verStr, logs, sup, tunBridge)
	if err != nil {
		log.Fatalf("init control server failed: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := srv.Start(ctx); err != nil {
		log.Fatalf("start control API on %s failed: %v", *listen, err)
	}
	logs.Add("kotctl", fmt.Sprintf("%s ready on http://%s (data=%s)", verStr, srv.Addr().String(), *dataDir))

	if tunBridge != nil {
		if err := tunBridge.StartListener(ctx); err != nil {
			logs.Add("tun", "WARNING: start TUN bridge listener failed: "+err.Error())
		}
	}

	if (*autoStart || ds.AutoStartCore) && exists && len(kc.Endpoints) > 0 {
		if err := sup.Start(ds); err != nil {
			logs.Add("kotctl", "WARNING: auto-start kot core failed: "+err.Error())
		} else if tunBridge != nil {
			tunBridge.UpdateMixedListen(sup.ActualMixedListen(kc.Mixed.Listen))
		}
	}

	<-ctx.Done()
	if tunBridge != nil {
		tunBridge.Close()
	}
	_ = sup.Stop()
	_ = srv.Close()
}
