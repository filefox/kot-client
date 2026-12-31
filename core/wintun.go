package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	wintunDownloadURL = "https://www.wintun.net/builds/wintun-0.14.1.zip"
	wintunZipSHA256   = "07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51"
	wintunAMD64SHA256 = "e5da8447dc2c320edc0fc52fa01885c103de8c118481f683643cacc3220dafce"
	wintunARM64SHA256 = "f7ba89005544be9d85231a9e0d5f23b2d15b3311667e2dad0debd344918a3f80"
)

func expectedWintunDLLSpec(goarch string) (zipEntry, wantSHA string, err error) {
	switch strings.ToLower(strings.TrimSpace(goarch)) {
	case "amd64":
		return "wintun/bin/amd64/wintun.dll", wintunAMD64SHA256, nil
	case "arm64":
		return "wintun/bin/arm64/wintun.dll", wintunARM64SHA256, nil
	default:
		return "", "", fmt.Errorf("unsupported Windows arch for wintun.dll: %s", goarch)
	}
}

func extractVerifiedWintunDLL(zipBytes []byte, goarch string) ([]byte, error) {
	zipSum := sha256.Sum256(zipBytes)
	if hex.EncodeToString(zipSum[:]) != wintunZipSHA256 {
		return nil, fmt.Errorf("wintun zip SHA-256 mismatch (got %s)", hex.EncodeToString(zipSum[:]))
	}
	entryName, wantSHA, err := expectedWintunDLLSpec(goarch)
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("open wintun zip: %w", err)
	}
	for _, f := range zr.File {
		if strings.EqualFold(filepath.ToSlash(f.Name), entryName) {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			raw, err := io.ReadAll(io.LimitReader(rc, 4<<20))
			_ = rc.Close()
			if err != nil {
				return nil, err
			}
			dllSum := sha256.Sum256(raw)
			if hex.EncodeToString(dllSum[:]) != wantSHA {
				return nil, fmt.Errorf("wintun.dll SHA-256 mismatch (got %s)", hex.EncodeToString(dllSum[:]))
			}
			return raw, nil
		}
	}
	return nil, fmt.Errorf("entry %s not found in wintun archive", entryName)
}

func findExistingWintunDLL(dataDir, coreBinPath string) string {
	var dirs []string
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		for _, prev := range dirs {
			if strings.EqualFold(prev, d) {
				return
			}
		}
		dirs = append(dirs, d)
	}
	if coreBinPath != "" {
		addDir(filepath.Dir(coreBinPath))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		addDir(filepath.Dir(exe))
	}
	if dataDir != "" {
		addDir(filepath.Join(dataDir, "bin"))
		addDir(dataDir)
	}
	for _, d := range dirs {
		p := filepath.Join(d, "wintun.dll")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > 16*1024 {
			return p
		}
	}
	return ""
}

// ensureWintunDLL locates an existing wintun.dll on Windows, or when allowDownload
// is true (e.g. TUN mode is enabled), downloads and SHA-256 verifies official
// Wintun 0.14.1 into <dataDir>/bin/wintun.dll.
func ensureWintunDLL(ctx context.Context, dataDir, coreBinPath string, allowDownload bool, logf func(string)) (string, error) {
	if runtime.GOOS != "windows" {
		return "", nil
	}
	if existing := findExistingWintunDLL(dataDir, coreBinPath); existing != "" {
		return existing, nil
	}
	if !allowDownload {
		return "", nil
	}
	if logf != nil {
		logf("未找到 wintun.dll，正在从官方源自动下载 Wintun 0.14.1 并校验 SHA-256...")
	}
	dlCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, wintunDownloadURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "kot-client/"+version)
	cli := &http.Client{Timeout: 30 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return "", fmt.Errorf("自动下载 wintun.dll 失败（请将 wintun.dll 放在 kot.exe 同目录）: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("自动下载 wintun.dll 返回 HTTP %d", resp.StatusCode)
	}
	zipBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", fmt.Errorf("读取 wintun.dll 安装包失败: %w", err)
	}
	dllBytes, err := extractVerifiedWintunDLL(zipBytes, runtime.GOARCH)
	if err != nil {
		return "", fmt.Errorf("校验 wintun.dll 失败: %w", err)
	}
	dstDir := filepath.Join(dataDir, "bin")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dstDir, "wintun.dll")
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, dllBytes, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if logf != nil {
		logf("wintun.dll 下载并校验成功: " + dst)
	}
	return dst, nil
}

// copyOptionalWintunFromArchive extracts wintun.dll next to coreDst if present in zipArchive.
func copyOptionalWintunFromArchive(zipArchive, coreDst string) error {
	if !strings.HasSuffix(strings.ToLower(zipArchive), ".zip") {
		return nil
	}
	dst := filepath.Join(filepath.Dir(coreDst), "wintun.dll")
	stage := dst + ".stage"
	if err := extractSingleBinaryFromArchive(zipArchive, []string{"wintun.dll"}, stage); err != nil {
		return nil
	}
	defer os.Remove(stage)
	if err := installBinaryAtomically(dst, stage, "windows"); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil
		}
		return err
	}
	return nil
}
