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
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	version   = "v0.4.0"
	commit    = ""
	buildDate = ""
)

func main() {
	dataDir := flag.String("data-dir", DefaultDataDir(), "kot-client data/config directory")
	listen := flag.String("listen", "127.0.0.1:18082", "local control HTTP API listen address")
	kotBin := flag.String("kot-bin", "", "bundled path to kot core binary (kot / kot.exe / libkot.so)")
	appBin := flag.String("app-bin", "", "path to desktop GUI executable for in-place self-update")
	appPID := flag.Int("app-pid", 0, "PID of desktop GUI parent process for self-update handoff")
	appVer := flag.String("app-version", "", "optional client app version override (e.g. from Android BuildConfig)")
	androidABI := flag.String("android-abi", "", "optional Android primary ABI (e.g. arm64-v8a / x86_64)")
	token := flag.String("token", "", "optional bearer/X-Kot-Token for control HTTP API")
	tunSock := flag.String("tun-sock", "", "optional Unix socket path for Android VpnService TUN fd bridge")
	tunMTU := flag.Int("tun-mtu", 1500, "MTU for Android gVisor TUN bridge")
	autoStart := flag.Bool("auto-start", false, "auto-start kot core when client.yaml has endpoints")
	noElevate := flag.Bool("no-elevate", false, "skip Windows UAC startup elevation prompt")
	waitPID := flag.Int("wait-pid", 0, "optional PID of exiting kotctl process to wait for before binding")
	flag.Parse()

	var uacDeclined bool
	var uacErr error
	if shouldAttemptWindowsElevation(runtime.GOOS, IsPrivileged(), *noElevate, *appPID) {
		launched, declined, err := RequestWindowsElevation(os.Args[1:])
		if launched {
			os.Exit(0)
		}
		uacDeclined = declined
		uacErr = err
	}
	if *waitPID > 0 && *waitPID != os.Getpid() {
		WaitForProcessExit(*waitPID, 10*time.Second)
	}

	if *token == "" {
		*token = os.Getenv("KOT_CTL_TOKEN")
	}
	if v := strings.TrimSpace(*appVer); v != "" {
		if !strings.HasPrefix(v, "v") && parseSemverTag(v).valid {
			v = "v" + v
		}
		version = v
	}

	absDir, err := filepath.Abs(*dataDir)
	if err == nil {
		*dataDir = absDir
	}
	_ = os.MkdirAll(*dataDir, 0o755)

	logs := NewLogBuffer(1500)
	if uacDeclined {
		logs.Add("kotctl", "Windows UAC 权限申请被用户拒绝，已降级为非特权模式（Tier-2 UDP / Tier-3 XHTTP）")
	} else if uacErr != nil {
		logs.Add("kotctl", "Windows UAC 提权失败，已降级为非特权模式（Tier-2 UDP / Tier-3 XHTTP）: "+uacErr.Error())
	}
	sup := NewSupervisor(*dataDir, logs)
	if strings.TrimSpace(*kotBin) != "" {
		sup.SetBundledBinary(*kotBin)
	}

	ds, _ := LoadAppSettings(*dataDir)
	setAndroidDNSServers(ds.AndroidDNS)
	// On Windows and macOS, admin/root privilege is decided per launch; never let an
	// old unprivileged raw-probe cache block a newly elevated session.
	if (runtime.GOOS == "windows" || runtime.GOOS == "darwin") && IsPrivileged() && ds.RawPrivChecked && !ds.RawPrivAvailable {
		ds.RawPrivChecked = false
		ds.RawPrivAvailable = false
		ds.RawPrivReason = ""
		_ = SaveAppSettings(*dataDir, ds)
	}
	// Migrate legacy KotBinaryPath that was previously auto-populated from -kot-bin:
	// if it matches the bundled path or no longer exists on disk, clear it so managed
	// core updates in <dataDir>/bin/ take precedence automatically.
	if ds.KotBinaryPath != "" {
		if ds.KotBinaryPath == strings.TrimSpace(*kotBin) {
			ds.KotBinaryPath = ""
			_ = SaveAppSettings(*dataDir, ds)
		} else if _, serr := os.Stat(ds.KotBinaryPath); serr != nil {
			ds.KotBinaryPath = ""
			_ = SaveAppSettings(*dataDir, ds)
		}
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

	meta := runtime.GOOS + "/" + runtime.GOARCH
	if c := strings.TrimSpace(commit); c != "" {
		meta += ", commit " + c
	}
	verStr := fmt.Sprintf("kotctl %s (%s)", version, meta)
	srv, err := NewControlServer(*dataDir, *listen, *token, verStr, logs, sup, tunBridge)
	if err != nil {
		log.Fatalf("init control server failed: %v", err)
	}

	updater := NewUpdater(UpdaterOptions{
		DataDir:       *dataDir,
		ClientVersion: version,
		AppBin:        *appBin,
		AppPID:        *appPID,
		AndroidABI:    *androidABI,
	}, logs, sup, srv.Settings, func() string {
		cfg, _ := srv.KotConfig()
		return sup.ActualMixedListen(cfg.Mixed.Listen)
	}, srv.SaveSettingsDirect)
	srv.SetUpdater(updater)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	WatchParentProcessExit(ctx, *appPID, stop)

	srv.SetElevateHandler(func(startCore bool) (bool, bool, error) {
		relaunchArgs := []string{
			"-data-dir", *dataDir,
			"-listen", *listen,
			"-no-elevate",
			"-wait-pid", strconv.Itoa(os.Getpid()),
		}
		if strings.TrimSpace(*kotBin) != "" {
			relaunchArgs = append(relaunchArgs, "-kot-bin", strings.TrimSpace(*kotBin))
		}
		if strings.TrimSpace(*appBin) != "" {
			relaunchArgs = append(relaunchArgs, "-app-bin", strings.TrimSpace(*appBin))
		}
		if *appPID > 0 {
			relaunchArgs = append(relaunchArgs, "-app-pid", fmt.Sprintf("%d", *appPID))
		}
		if strings.TrimSpace(*appVer) != "" {
			relaunchArgs = append(relaunchArgs, "-app-version", strings.TrimSpace(*appVer))
		}
		if strings.TrimSpace(*token) != "" {
			relaunchArgs = append(relaunchArgs, "-token", strings.TrimSpace(*token))
		}
		if startCore {
			relaunchArgs = append(relaunchArgs, "-auto-start")
		}
		return RequestDesktopElevation(relaunchArgs)
	}, stop)

	if err := srv.Start(ctx); err != nil {
		log.Fatalf("start control API on %s failed: %v", *listen, err)
	}
	logs.Add("kotctl", fmt.Sprintf("%s ready on http://%s (data=%s)", verStr, srv.Addr().String(), *dataDir))

	updater.StartBackground(ctx)
	srv.StartRuleAutoUpdater(ctx)

	if tunBridge != nil {
		if err := tunBridge.StartListener(ctx); err != nil {
			logs.Add("tun", "WARNING: start TUN bridge listener failed: "+err.Error())
		}
	}

	// Clean up any orphaned kot core left behind by a previous hard-exit on desktop/mobile.
	sup.cleanupStaleProcess()

	if shouldAutoStartCore(*autoStart, ds, exists, len(kc.Endpoints)) {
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

func shouldAutoStartCore(cliAutoStart bool, ds AppSettings, cfgExists bool, endpointCount int) bool {
	if !cfgExists || endpointCount <= 0 {
		return false
	}
	if cliAutoStart {
		return true
	}
	return ds.AutoStartCore && !ds.UserStoppedCore
}

func shouldAttemptWindowsElevation(goos string, isPriv, noElevate bool, appPID int) bool {
	return goos == "windows" && !isPriv && !noElevate && appPID > 0
}
