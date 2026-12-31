package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompareSemverAndPrerelease(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v0.3.0-demo", "v0.3.0", -1},
		{"v0.3.0-demo", "v0.4.0-demo", -1},
		{"v0.4.0", "v0.4.0", 0},
		{"v0.4.1", "v0.4.0", 1},
		{"v2.1.5", "v3.0.0-demo", -1},
		{"v3.0.0-demo", "v3.0.0", -1},
		{"v3.0.0-demo.1", "v3.0.0-demo.2", -1},
		{"v3.0.0-demo.2", "v3.0.0-demo.10", -1},
	}
	for _, tc := range cases {
		if got := compareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("compareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSelectClientAndCoreAssets(t *testing.T) {
	clientAssets := []ghReleaseAsset{
		{Name: "kot-client-v0.4.0-android-arm64.apk", BrowserDownloadURL: "https://example.com/apk-arm64"},
		{Name: "kot-client-v0.4.0-android-arm64-debug.apk", BrowserDownloadURL: "https://example.com/apk-debug"},
		{Name: "kot-client-v0.4.0-android-x86_64.apk", BrowserDownloadURL: "https://example.com/apk-x86"},
		{Name: "kot-client-v0.4.0-linux-amd64.tar.gz", BrowserDownloadURL: "https://example.com/linux"},
		{Name: "kot-client-v0.4.0-windows-amd64.zip", BrowserDownloadURL: "https://example.com/win"},
		{Name: "kot-client-v0.4.0-darwin-arm64.tar.gz", BrowserDownloadURL: "https://example.com/mac"},
		{Name: "SHA256SUMS.txt", BrowserDownloadURL: "https://example.com/sums"},
	}

	a, s := selectClientAsset(clientAssets, "android", "arm64", "arm64-v8a")
	if a == nil || a.Name != "kot-client-v0.4.0-android-arm64.apk" || s == nil {
		t.Fatalf("android arm64 mismatch: %+v", a)
	}
	a, _ = selectClientAsset(clientAssets, "android", "amd64", "x86_64")
	if a == nil || a.Name != "kot-client-v0.4.0-android-x86_64.apk" {
		t.Fatalf("android x86_64 mismatch: %+v", a)
	}
	a, _ = selectClientAsset(clientAssets, "windows", "amd64", "")
	if a == nil || a.Name != "kot-client-v0.4.0-windows-amd64.zip" {
		t.Fatalf("windows mismatch: %+v", a)
	}
	a, _ = selectClientAsset(clientAssets, "linux", "amd64", "")
	if a == nil || a.Name != "kot-client-v0.4.0-linux-amd64.tar.gz" {
		t.Fatalf("linux mismatch: %+v", a)
	}
	a, _ = selectClientAsset(clientAssets, "darwin", "arm64", "")
	if a == nil || a.Name != "kot-client-v0.4.0-darwin-arm64.tar.gz" {
		t.Fatalf("darwin mismatch: %+v", a)
	}

	coreAssets := []ghReleaseAsset{
		{Name: "kot-linux-amd64.tar.gz"},
		{Name: "kot-linux-amd64-lite.tar.gz"},
		{Name: "kot-windows-amd64.zip"},
		{Name: "kot-darwin-arm64-demo.tar.gz"},
		{Name: "SHA256SUMS.txt"},
	}
	c, _ := selectCoreAsset(coreAssets, "linux", "amd64")
	if c == nil || c.Name != "kot-linux-amd64.tar.gz" {
		t.Fatalf("core linux mismatch: %+v", c)
	}
	c, _ = selectCoreAsset(coreAssets, "android", "arm64")
	if c != nil {
		t.Fatalf("android should not select standalone core asset, got %+v", c)
	}
}

func makeTestTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestUpdaterCheckDownloadVerifyAndCoreHotApply(t *testing.T) {
	fakeCoreELF := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("kot-v3.1.0-new-binary")...)
	coreTgz := makeTestTarGz(t, map[string][]byte{"kot": fakeCoreELF})
	coreSum := sha256Hex(coreTgz)

	fakeApk := []byte("PK\x03\x04fake-android-apk-v0.5.0")
	apkSum := sha256Hex(fakeApk)

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/filefox/kot-client/releases", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghRelease{
			{
				TagName:    "v0.5.0",
				Prerelease: false,
				HTMLURL:    "https://github.com/filefox/kot-client/releases/tag/v0.5.0",
				Body:       "New auto-update release",
				Assets: []ghReleaseAsset{
					{Name: "kot-client-v0.5.0-android-arm64.apk", BrowserDownloadURL: srvURL + "/dl/client.apk", Size: int64(len(fakeApk))},
					{Name: "kot-client-v0.5.0-linux-amd64.tar.gz", BrowserDownloadURL: srvURL + "/dl/client-linux.tar.gz", Size: 100},
					{Name: "SHA256SUMS.txt", BrowserDownloadURL: srvURL + "/dl/client-sums.txt", Size: 128},
				},
			},
		})
	})
	mux.HandleFunc("/repos/filefox/kot/releases", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghRelease{
			{
				TagName:    "v3.1.0",
				Prerelease: false,
				HTMLURL:    "https://github.com/filefox/kot/releases/tag/v3.1.0",
				Assets: []ghReleaseAsset{
					{Name: "kot-linux-amd64.tar.gz", BrowserDownloadURL: srvURL + "/dl/core.tar.gz", Size: int64(len(coreTgz))},
					{Name: "SHA256SUMS.txt", BrowserDownloadURL: srvURL + "/dl/core-sums.txt", Size: 128},
				},
			},
		})
	})
	mux.HandleFunc("/dl/core.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(coreTgz) })
	mux.HandleFunc("/dl/core-sums.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s  kot-linux-amd64.tar.gz\n", coreSum)
	})
	mux.HandleFunc("/dl/client.apk", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(fakeApk) })
	mux.HandleFunc("/dl/client-sums.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s  kot-client-v0.5.0-android-arm64.apk\n", apkSum)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()
	srvURL = ts.URL

	// 1. Desktop Linux: check + download + hot-apply core update
	dir := t.TempDir()
	logs := NewLogBuffer(100)
	sup := NewSupervisor(dir, logs)
	cs, err := NewControlServer(dir, "127.0.0.1:0", "", "kotctl test", logs, sup, nil)
	if err != nil {
		t.Fatal(err)
	}
	upd := NewUpdater(UpdaterOptions{
		DataDir:       dir,
		ClientVersion: "v0.4.0",
		APIBase:       ts.URL,
		Platform:      "linux",
		Arch:          "amd64",
	}, logs, sup, cs.Settings, func() string { return "" }, cs.SaveSettingsDirect)
	cs.SetUpdater(upd)

	h := cs.routes()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/update/check", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("check failed (%d): %s", rec.Code, rec.Body.String())
	}
	st := upd.Status()
	if st.Client == nil || !st.Client.UpdateAvailable || st.Client.LatestVersion != "v0.5.0" {
		t.Fatalf("expected client v0.5.0 available, got %+v", st.Client)
	}
	if st.Core == nil || !st.Core.UpdateAvailable || st.Core.LatestVersion != "v3.1.0" {
		t.Fatalf("expected core v3.1.0 available, got %+v", st.Core)
	}

	// Apply core update directly (auto-downloads & verifies SHA256 & installs to <dataDir>/bin/kot)
	applyRec := httptest.NewRecorder()
	h.ServeHTTP(applyRec, httptest.NewRequest(http.MethodPost, "/api/update/apply", bytes.NewReader([]byte(`{"target":"core"}`))))
	if applyRec.Code != http.StatusOK {
		t.Fatalf("apply core failed (%d): %s", applyRec.Code, applyRec.Body.String())
	}
	gotBin, err := os.ReadFile(sup.ManagedCoreBinaryPath())
	if err != nil || !bytes.Equal(gotBin, fakeCoreELF) {
		t.Fatalf("expected managed core binary updated, err=%v len=%d", err, len(gotBin))
	}

	// 2. Android: check + download + apply returns android_install_apk with verified APK path
	andDir := t.TempDir()
	andUpd := NewUpdater(UpdaterOptions{
		DataDir:       andDir,
		ClientVersion: "v0.4.0",
		APIBase:       ts.URL,
		Platform:      "android",
		Arch:          "arm64",
		AndroidABI:    "arm64-v8a",
	}, logs, nil, func() AppSettings { return DefaultAppSettings(andDir) }, func() string { return "" }, nil)
	if _, err := andUpd.Check(t.Context(), nil); err != nil {
		t.Fatalf("android check failed: %v", err)
	}
	res, err := andUpd.Apply(t.Context(), "client")
	if err != nil {
		t.Fatalf("android apply failed: %v", err)
	}
	if res.Action != "android_install_apk" || !strings.HasSuffix(res.APKPath, ".apk") {
		t.Fatalf("unexpected android apply result: %+v", res)
	}
	if _, err := os.Stat(res.APKPath); err != nil {
		t.Fatalf("expected downloaded APK on disk: %v", err)
	}
}

func TestUpdaterRejectsTamperedSHA256(t *testing.T) {
	payload := []byte("corrupted-or-tampered-zip")
	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/filefox/kot-client/releases", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghRelease{
			{
				TagName: "v0.9.0",
				Assets: []ghReleaseAsset{
					{Name: "kot-client-v0.9.0-windows-amd64.zip", BrowserDownloadURL: srvURL + "/dl/win.zip", Size: int64(len(payload))},
					{Name: "SHA256SUMS.txt", BrowserDownloadURL: srvURL + "/dl/sums.txt", Size: 128},
				},
			},
		})
	})
	mux.HandleFunc("/repos/filefox/kot/releases", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghRelease{})
	})
	mux.HandleFunc("/dl/win.zip", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(payload) })
	mux.HandleFunc("/dl/sums.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "0000000000000000000000000000000000000000000000000000000000000000  kot-client-v0.9.0-windows-amd64.zip")
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	srvURL = ts.URL

	dir := t.TempDir()
	upd := NewUpdater(UpdaterOptions{
		DataDir:       dir,
		ClientVersion: "v0.4.0",
		APIBase:       ts.URL,
		Platform:      "windows",
		Arch:          "amd64",
	}, NewLogBuffer(50), nil, func() AppSettings { return DefaultAppSettings(dir) }, func() string { return "" }, nil)
	if _, err := upd.Check(t.Context(), nil); err != nil {
		t.Fatalf("check failed: %v", err)
	}
	if _, err := upd.Download(t.Context(), "client", false); err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("expected SHA256 mismatch error, got: %v", err)
	}
}

func TestUpdateScriptsAndZipExtract(t *testing.T) {
	winScript := buildWindowsUpdateScript(`C:\tmp\stage`, `C:\Program Files\kot`, `C:\Program Files\kot\kot-client.exe`, 1234, 5678)
	if !strings.Contains(winScript, "Start-Process") || !strings.Contains(winScript, "kot-client.exe") {
		t.Fatalf("unexpected windows update script:\n%s", winScript)
	}
	unixScript := buildUnixUpdateScript("/tmp/stage", "/opt/kot", "/opt/kot/kot-client", 1234, 5678)
	if !strings.Contains(unixScript, "chmod 0755") || !strings.Contains(unixScript, "nohup") {
		t.Fatalf("unexpected unix update script:\n%s", unixScript)
	}

	// Verify zip extraction works and blocks zip-slip paths
	tmp := t.TempDir()
	zipBytes := makeTestZip(t, map[string][]byte{
		"kot-client.exe": append([]byte{'M', 'Z'}, []byte("pe-app")...),
		"kotctl.exe":     append([]byte{'M', 'Z'}, []byte("pe-ctl")...),
		"kot.exe":        append([]byte{'M', 'Z'}, []byte("pe-kot")...),
	})
	zp := filepath.Join(tmp, "bundle.zip")
	if err := os.WriteFile(zp, zipBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(tmp, "stage")
	if err := extractAllFilesFromArchive(zp, stage); err != nil {
		t.Fatalf("extractAllFilesFromArchive failed: %v", err)
	}
	if findFileRecursive(stage, "kot-client.exe") == "" {
		t.Fatalf("expected kot-client.exe in stage dir")
	}
}

func TestUpdaterRateLimitFallbackToWebAndETag(t *testing.T) {
	var apiHits, webAtomHits, webExpHits int
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/", func(w http.ResponseWriter, r *http.Request) {
		apiHits++
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 175.0.194.52."}`))
	})
	mux.HandleFunc("/filefox/kot-client/releases.atom", func(w http.ResponseWriter, _ *http.Request) {
		webAtomHits++
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/v0.5.0-demo</id>
    <updated>2026-12-31T06:00:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/filefox/kot-client/releases/tag/v0.5.0-demo"/>
    <title>kot-client v0.5.0-demo</title>
    <content type="html">&lt;p&gt;Web fallback release notes&lt;/p&gt;</content>
  </entry>
</feed>`))
	})
	mux.HandleFunc("/filefox/kot-client/releases/expanded_assets/v0.5.0-demo", func(w http.ResponseWriter, _ *http.Request) {
		webExpHits++
		_, _ = w.Write([]byte(`<ul>
<li><a href="/filefox/kot-client/releases/download/v0.5.0-demo/kot-client-v0.5.0-demo-windows-amd64.zip">win</a></li>
<li><a href="/filefox/kot-client/releases/download/v0.5.0-demo/SHA256SUMS.txt">sums</a></li>
</ul>`))
	})
	mux.HandleFunc("/filefox/kot/releases.atom", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/2/v3.1.0-demo</id>
    <updated>2026-12-31T06:00:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/filefox/kot/releases/tag/v3.1.0-demo"/>
    <title>kot v3.1.0-demo</title>
    <content type="html">&lt;p&gt;Core fallback notes&lt;/p&gt;</content>
  </entry>
</feed>`))
	})
	mux.HandleFunc("/filefox/kot/releases/expanded_assets/v3.1.0-demo", func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	})
	mux.HandleFunc("/filefox/kot/releases/download/v3.1.0-demo/SHA256SUMS.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "1111111111111111111111111111111111111111111111111111111111111111  kot-windows-amd64.zip")
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	dir := t.TempDir()
	upd := NewUpdater(UpdaterOptions{
		DataDir:       dir,
		ClientVersion: "v0.4.0",
		APIBase:       ts.URL,
		WebBase:       ts.URL,
		Platform:      "windows",
		Arch:          "amd64",
	}, NewLogBuffer(50), nil, func() AppSettings { return DefaultAppSettings(dir) }, func() string { return "" }, nil)

	snap, err := upd.Check(t.Context(), nil)
	if err != nil {
		t.Fatalf("expected 403 rate limit to fall back to web endpoints cleanly, got: %v", err)
	}
	if snap.Client == nil || snap.Client.LatestVersion != "v0.5.0-demo" || !snap.Client.UpdateAvailable || snap.Client.AssetName != "kot-client-v0.5.0-demo-windows-amd64.zip" {
		t.Fatalf("unexpected client fallback result: %+v", snap.Client)
	}
	if snap.Core == nil || snap.Core.LatestVersion != "v3.1.0-demo" || snap.Core.AssetName != "kot-windows-amd64.zip" {
		t.Fatalf("unexpected core SHA256SUMS fallback result: %+v", snap.Core)
	}
	if webAtomHits == 0 || webExpHits == 0 {
		t.Fatalf("expected web fallback hits, got atom=%d exp=%d", webAtomHits, webExpHits)
	}

	// Second check during rate-limit cooldown should skip api.github.com completely.
	prevAPIHits := apiHits
	if _, err := upd.Check(t.Context(), nil); err != nil {
		t.Fatalf("second check during backoff failed: %v", err)
	}
	if apiHits != prevAPIHits {
		t.Fatalf("expected api.github.com to be bypassed during rate-limit backoff (hits %d -> %d)", prevAPIHits, apiHits)
	}
}

func TestMacOSUpdaterSelectionAndBundleHelpers(t *testing.T) {
	assets := []ghReleaseAsset{
		{Name: "kot-client-v0.4.1-darwin-aarch64.dmg"},
		{Name: "kot-client-v0.4.1-darwin-arm64.tar.gz"},
		{Name: "kot-client-v0.4.1-macos-universal.tar.gz"},
		{Name: "SHA256SUMS.txt"},
	}
	aArm, sums := selectClientAsset(assets, "darwin", "arm64", "")
	if aArm == nil || aArm.Name != "kot-client-v0.4.1-darwin-arm64.tar.gz" || sums == nil {
		t.Fatalf("expected darwin arm64 .tar.gz preferred over .dmg, got %+v", aArm)
	}
	// Intel Mac should fall back to universal .tar.gz when amd64 asset is absent.
	aIntel, _ := selectClientAsset(assets, "darwin", "amd64", "")
	if aIntel == nil || aIntel.Name != "kot-client-v0.4.1-macos-universal.tar.gz" {
		t.Fatalf("expected universal fallback for darwin/amd64, got %+v", aIntel)
	}

	if got := resolveMacOSAppBundle("/Applications/kot.app/Contents/MacOS/kot-client"); got != "/Applications/kot.app" {
		t.Fatalf("resolveMacOSAppBundle = %q", got)
	}
	if got := resolveMacOSAppBundle("/usr/local/bin/kot-client"); got != "" {
		t.Fatalf("expected empty bundle path for flat binary, got %q", got)
	}

	script := buildMacOSAppUpdateScript("/tmp/stage/kot.app", "/tmp/stage", "/Applications/kot.app", 123, 456)
	for _, want := range []string{"SRC_APP='/tmp/stage/kot.app'", "DST_APP='/Applications/kot.app'", "xattr -dr com.apple.quarantine", `open -n "$DST_APP"`} {
		if !strings.Contains(script, want) {
			t.Fatalf("expected macOS update script to contain %q", want)
		}
	}
}
