package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultClientUpdateRepo = "filefox/kot-client"
	defaultCoreUpdateRepo   = "filefox/kot"
	defaultGitHubAPIBase    = "https://api.github.com"
	defaultGitHubWebBase    = "https://github.com"
	maxUpdaterAssetBytes    = 256 << 20 // 256 MiB safety cap
	updateCheckInterval     = 6 * time.Hour
)

type ghReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type ghRelease struct {
	TagName     string           `json:"tag_name"`
	Name        string           `json:"name"`
	Body        string           `json:"body"`
	Draft       bool             `json:"draft"`
	Prerelease  bool             `json:"prerelease"`
	HTMLURL     string           `json:"html_url"`
	PublishedAt string           `json:"published_at"`
	Assets      []ghReleaseAsset `json:"assets"`
}

type UpdateTargetInfo struct {
	Target          string `json:"target"` // "client" | "core"
	Repo            string `json:"repo"`
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Ignored         bool   `json:"ignored,omitempty"`
	Prerelease      bool   `json:"prerelease,omitempty"`
	ReleaseURL      string `json:"release_url,omitempty"`
	PublishedAt     string `json:"published_at,omitempty"`
	ReleaseNotes    string `json:"release_notes,omitempty"`
	AssetName       string `json:"asset_name,omitempty"`
	AssetURL        string `json:"asset_url,omitempty"`
	AssetSize       int64  `json:"asset_size,omitempty"`
	ChecksumsURL    string `json:"checksums_url,omitempty"`
	CanAutoApply    bool   `json:"can_auto_apply"`
}

type UpdateStatusSnapshot struct {
	State               string            `json:"state"` // idle | checking | available | downloading | verifying | ready | applying | applied | error
	ActiveTarget        string            `json:"active_target,omitempty"`
	Progress            int               `json:"progress"`
	DownloadedBytes     int64             `json:"downloaded_bytes,omitempty"`
	TotalBytes          int64             `json:"total_bytes,omitempty"`
	Message             string            `json:"message,omitempty"`
	Error               string            `json:"error,omitempty"`
	LastChecked         string            `json:"last_checked,omitempty"`
	AutoApplyReady      bool              `json:"auto_apply_ready,omitempty"`
	DownloadedVersion   string            `json:"downloaded_version,omitempty"`
	DownloadedPath      string            `json:"downloaded_path,omitempty"`
	DownloadedSHA256    string            `json:"downloaded_sha256,omitempty"`
	Platform            string            `json:"platform"`
	Arch                string            `json:"arch"`
	AndroidABI          string            `json:"android_abi,omitempty"`
	CanSelfUpdateClient bool              `json:"can_self_update_client"`
	CanSelfUpdateCore   bool              `json:"can_self_update_core"`
	Client              *UpdateTargetInfo `json:"client,omitempty"`
	Core                *UpdateTargetInfo `json:"core,omitempty"`
}

type ApplyUpdateResult struct {
	OK      bool   `json:"ok"`
	Action  string `json:"action"` // "exit_and_relaunch" | "android_install_apk" | "core_restarted" | "core_updated"
	Target  string `json:"target"`
	Version string `json:"version"`
	APKPath string `json:"apk_path,omitempty"`
	Message string `json:"message,omitempty"`
}

type parsedSemver struct {
	major int
	minor int
	patch int
	pre   []string
	valid bool
}

func parseSemverTag(raw string) parsedSemver {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	if m := semverFullRe.FindString(s); m != "" {
		s = m
	}
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		s = s[1:]
	}
	var preStr string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		preStr = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return parsedSemver{}
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat := 0
	var err3 error
	if len(parts) == 3 {
		pat, err3 = strconv.Atoi(parts[2])
	}
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return parsedSemver{}
	}
	var pre []string
	if preStr != "" {
		pre = strings.Split(preStr, ".")
	}
	return parsedSemver{major: maj, minor: min, patch: pat, pre: pre, valid: true}
}

// compareSemver returns -1 if a < b, 0 if a == b, +1 if a > b (SemVer 2.0.0).
func compareSemver(a, b string) int {
	pa := parseSemverTag(a)
	pb := parseSemverTag(b)
	if !pa.valid || !pb.valid {
		return strings.Compare(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	if pa.major != pb.major {
		if pa.major < pb.major {
			return -1
		}
		return 1
	}
	if pa.minor != pb.minor {
		if pa.minor < pb.minor {
			return -1
		}
		return 1
	}
	if pa.patch != pb.patch {
		if pa.patch < pb.patch {
			return -1
		}
		return 1
	}
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0
	}
	if len(pa.pre) == 0 {
		return 1
	}
	if len(pb.pre) == 0 {
		return -1
	}
	n := len(pa.pre)
	if len(pb.pre) < n {
		n = len(pb.pre)
	}
	for i := 0; i < n; i++ {
		if pa.pre[i] == pb.pre[i] {
			continue
		}
		na, errA := strconv.Atoi(pa.pre[i])
		nb, errB := strconv.Atoi(pb.pre[i])
		switch {
		case errA == nil && errB == nil:
			if na < nb {
				return -1
			}
			return 1
		case errA == nil:
			return -1
		case errB == nil:
			return 1
		default:
			if pa.pre[i] < pb.pre[i] {
				return -1
			}
			return 1
		}
	}
	if len(pa.pre) < len(pb.pre) {
		return -1
	}
	if len(pa.pre) > len(pb.pre) {
		return 1
	}
	return 0
}

type UpdaterOptions struct {
	DataDir       string
	ClientVersion string
	AppBin        string
	AppPID        int
	AndroidABI    string
	ClientRepo    string
	CoreRepo      string
	APIBase       string
	WebBase       string // optional override for GitHub web fallback (https://github.com)
	Platform      string // optional override for testing
	Arch          string // optional override for testing
}

type cachedReleaseList struct {
	etag     string
	releases []ghRelease
}

type Updater struct {
	dataDir       string
	clientVersion string
	appBin        string
	appPID        int
	androidABI    string
	clientRepo    string
	coreRepo      string
	apiBase       string
	webBase       string
	platform      string
	arch          string

	logs          *LogBuffer
	sup           *Supervisor
	getSettings   func() AppSettings
	getMixedAddr  func() string
	saveSettings  func(AppSettings) error

	mu                  sync.RWMutex
	opMu                sync.Mutex
	snap                UpdateStatusSnapshot
	apiCache            map[string]cachedReleaseList
	apiRateLimitedUntil time.Time
}

func NewUpdater(opts UpdaterOptions, logs *LogBuffer, sup *Supervisor, getSettings func() AppSettings, getMixedAddr func() string, saveSettings func(AppSettings) error) *Updater {
	plat := strings.TrimSpace(opts.Platform)
	if plat == "" {
		plat = runtime.GOOS
		if opts.AndroidABI != "" {
			plat = "android"
		}
	}
	arch := strings.TrimSpace(opts.Arch)
	if arch == "" {
		arch = runtime.GOARCH
	}
	cRepo := strings.TrimSpace(opts.ClientRepo)
	if cRepo == "" {
		cRepo = defaultClientUpdateRepo
	}
	kRepo := strings.TrimSpace(opts.CoreRepo)
	if kRepo == "" {
		kRepo = defaultCoreUpdateRepo
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBase), "/")
	if apiBase == "" {
		apiBase = defaultGitHubAPIBase
	}
	webBase := strings.TrimRight(strings.TrimSpace(opts.WebBase), "/")
	if webBase == "" && apiBase == defaultGitHubAPIBase {
		webBase = defaultGitHubWebBase
	}
	cVer := strings.TrimSpace(opts.ClientVersion)
	if cVer == "" {
		cVer = version
	}
	if !strings.HasPrefix(cVer, "v") && parseSemverTag(cVer).valid {
		cVer = "v" + cVer
	}

	u := &Updater{
		dataDir:       opts.DataDir,
		clientVersion: cVer,
		appBin:        strings.TrimSpace(opts.AppBin),
		appPID:        opts.AppPID,
		androidABI:    strings.TrimSpace(opts.AndroidABI),
		clientRepo:    cRepo,
		coreRepo:      kRepo,
		apiBase:       apiBase,
		webBase:       webBase,
		platform:      plat,
		arch:          arch,
		logs:          logs,
		sup:           sup,
		getSettings:   getSettings,
		getMixedAddr:  getMixedAddr,
		saveSettings:  saveSettings,
		apiCache:      make(map[string]cachedReleaseList),
	}
	u.snap = UpdateStatusSnapshot{
		State:               "idle",
		Platform:            plat,
		Arch:                arch,
		AndroidABI:          u.androidABI,
		CanSelfUpdateClient: plat == "windows" || plat == "linux" || plat == "darwin" || plat == "android",
		CanSelfUpdateCore:   plat != "android" && plat != "ios",
	}
	return u
}

func (u *Updater) updatesDir() string {
	return filepath.Join(u.dataDir, "updates")
}

func (u *Updater) Status() UpdateStatusSnapshot {
	u.mu.RLock()
	defer u.mu.RUnlock()
	cp := u.snap
	if u.snap.Client != nil {
		c := *u.snap.Client
		cp.Client = &c
	}
	if u.snap.Core != nil {
		k := *u.snap.Core
		cp.Core = &k
	}
	return cp
}

func (u *Updater) logf(format string, args ...any) {
	if u.logs != nil {
		u.logs.Add("update", fmt.Sprintf(format, args...))
	}
}

func (u *Updater) proxyURLIfRunning() string {
	if u.sup == nil || u.getSettings == nil || u.getMixedAddr == nil {
		return ""
	}
	ds := u.getSettings()
	if u.sup.Status(ds.KotBinaryPath).State != StateRunning {
		return ""
	}
	addr := normalizeLoopbackAddr(u.getMixedAddr())
	if addr == "" {
		return ""
	}
	return "http://" + addr
}

func (u *Updater) doWithFallback(ctx context.Context, timeout time.Duration, fn func(cli *http.Client) error) error {
	proxyStr := u.proxyURLIfRunning()
	var clients []*http.Client
	if proxyStr != "" {
		if pu, err := url.Parse(proxyStr); err == nil {
			clients = append(clients, &http.Client{
				Timeout:   timeout,
				Transport: &http.Transport{Proxy: http.ProxyURL(pu)},
			})
		}
	}
	clients = append(clients, &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment},
	})
	var lastErr error
	for _, cli := range clients {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := fn(cli); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID      string     `xml:"id"`
	Title   string     `xml:"title"`
	Updated string     `xml:"updated"`
	Links   []atomLink `xml:"link"`
	Content string     `xml:"content"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

var (
	htmlTagRe       = regexp.MustCompile(`<[^>]+>`)
	multiBlankRe    = regexp.MustCompile(`\n{3,}`)
	githubTokenEnvs = []string{"GITHUB_TOKEN", "GH_TOKEN"}
)

func githubAuthToken() string {
	for _, k := range githubTokenEnvs {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func stripHTMLToText(raw string) string {
	s := strings.ReplaceAll(raw, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	s = strings.ReplaceAll(s, "</p>", "\n")
	s = strings.ReplaceAll(s, "</li>", "\n")
	s = strings.ReplaceAll(s, "</h2>", "\n")
	s = strings.ReplaceAll(s, "</h3>", "\n")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		out = append(out, strings.TrimSpace(ln))
	}
	cleaned := strings.TrimSpace(multiBlankRe.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
	if len(cleaned) > 4096 {
		cleaned = cleaned[:4096]
	}
	return cleaned
}

func extractTagFromAtomEntry(e atomEntry) string {
	for _, l := range e.Links {
		if idx := strings.Index(l.Href, "/releases/tag/"); idx >= 0 {
			tag := l.Href[idx+len("/releases/tag/"):]
			if q := strings.IndexAny(tag, "?#"); q >= 0 {
				tag = tag[:q]
			}
			if decoded, err := url.PathUnescape(tag); err == nil && strings.TrimSpace(decoded) != "" {
				return strings.TrimSpace(decoded)
			}
			if strings.TrimSpace(tag) != "" {
				return strings.TrimSpace(tag)
			}
		}
	}
	if idx := strings.LastIndex(e.ID, "/"); idx >= 0 && idx+1 < len(e.ID) {
		return strings.TrimSpace(e.ID[idx+1:])
	}
	return ""
}

func isLikelyPrereleaseTag(tag, title string) bool {
	if p := parseSemverTag(tag); p.valid && len(p.pre) > 0 {
		return true
	}
	lowTitle := strings.ToLower(title)
	return strings.Contains(lowTitle, "pre-release") || strings.Contains(lowTitle, "prerelease")
}

func parseExpandedAssetsHTML(body, webBase, repo, tag string) []ghReleaseAsset {
	escRepo := regexp.QuoteMeta(repo)
	escTag := regexp.QuoteMeta(url.PathEscape(tag))
	// Match both raw and path-escaped tag forms in href attributes.
	re := regexp.MustCompile(`(?i)href="(/[^"]*` + escRepo + `/releases/download/(?:` + escTag + `|` + regexp.QuoteMeta(tag) + `)/([^"?#]+))"`)
	matches := re.FindAllStringSubmatch(body, -1)
	seen := make(map[string]struct{}, len(matches))
	assets := make([]ghReleaseAsset, 0, len(matches))
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		name, err := url.PathUnescape(m[2])
		if err != nil || strings.TrimSpace(name) == "" {
			name = m[2]
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		dlURL := fmt.Sprintf("%s/%s/releases/download/%s/%s", webBase, repo, url.PathEscape(tag), url.PathEscape(name))
		assets = append(assets, ghReleaseAsset{
			Name:               name,
			BrowserDownloadURL: dlURL,
		})
	}
	return assets
}

func parseAssetsFromSHA256Sums(content, webBase, repo, tag string) []ghReleaseAsset {
	seen := make(map[string]struct{})
	var assets []ghReleaseAsset
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || len(fields[0]) != 64 {
			continue
		}
		name := filepath.Base(strings.TrimPrefix(fields[1], "*"))
		if name == "" || name == "." || name == "/" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		assets = append(assets, ghReleaseAsset{
			Name:               name,
			BrowserDownloadURL: fmt.Sprintf("%s/%s/releases/download/%s/%s", webBase, repo, url.PathEscape(tag), url.PathEscape(name)),
		})
	}
	if len(assets) > 0 {
		if _, ok := seen["SHA256SUMS.txt"]; !ok {
			assets = append(assets, ghReleaseAsset{
				Name:               "SHA256SUMS.txt",
				BrowserDownloadURL: fmt.Sprintf("%s/%s/releases/download/%s/SHA256SUMS.txt", webBase, repo, url.PathEscape(tag)),
			})
		}
	}
	return assets
}

func (u *Updater) fetchWebURL(ctx context.Context, rawURL, accept string) (body []byte, finalURL string, err error) {
	ds := AppSettings{}
	if u.getSettings != nil {
		ds = u.getSettings()
	}
	urls := []string{rawURL}
	if m := strings.TrimSpace(ds.UpdateMirrorURL); m != "" {
		urls = append(urls, applyMirror(rawURL, m))
	}
	var lastErr error
	for _, target := range urls {
		err := u.doWithFallback(ctx, 18*time.Second, func(cli *http.Client) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			if err != nil {
				return err
			}
			if accept != "" {
				req.Header.Set("Accept", accept)
			}
			req.Header.Set("User-Agent", "kot-client/"+u.clientVersion)
			resp, err := cli.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
				return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
			}
			data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if err != nil {
				return err
			}
			body = data
			if resp.Request != nil && resp.Request.URL != nil {
				finalURL = resp.Request.URL.String()
			}
			return nil
		})
		if err == nil {
			return body, finalURL, nil
		}
		lastErr = err
	}
	return nil, "", lastErr
}

// fetchLatestReleaseViaWeb queries github.com web endpoints (releases/latest,
// releases.atom, releases/expanded_assets, SHA256SUMS.txt), which are NOT
// subject to api.github.com's 60 req/hr unauthenticated IP rate limit.
func (u *Updater) fetchLatestReleaseViaWeb(ctx context.Context, repo string, includePrerelease bool) (*ghRelease, error) {
	if u.webBase == "" {
		return nil, errors.New("GitHub web fallback disabled")
	}

	// 1. Fetch releases.atom to get recent releases, timestamps, and notes.
	var entries []atomEntry
	atomURL := fmt.Sprintf("%s/%s/releases.atom", u.webBase, repo)
	if atomBytes, _, err := u.fetchWebURL(ctx, atomURL, "application/atom+xml, application/xml, text/xml"); err == nil {
		var feed atomFeed
		if xml.Unmarshal(atomBytes, &feed) == nil {
			entries = feed.Entries
		}
	}

	var chosen *ghRelease
	if !includePrerelease {
		// Authoritative latest non-prerelease tag via github.com/<repo>/releases/latest
		latestURL := fmt.Sprintf("%s/%s/releases/latest", u.webBase, repo)
		if body, finalURL, err := u.fetchWebURL(ctx, latestURL, "application/json"); err == nil {
			var latestMeta struct {
				TagName string `json:"tag_name"`
			}
			tag := ""
			if json.Unmarshal(body, &latestMeta) == nil && strings.TrimSpace(latestMeta.TagName) != "" {
				tag = strings.TrimSpace(latestMeta.TagName)
			} else if idx := strings.Index(finalURL, "/releases/tag/"); idx >= 0 {
				t := finalURL[idx+len("/releases/tag/"):]
				if q := strings.IndexAny(t, "?#"); q >= 0 {
					t = t[:q]
				}
				if dec, err := url.PathUnescape(t); err == nil {
					tag = strings.TrimSpace(dec)
				} else {
					tag = strings.TrimSpace(t)
				}
			}
			if tag != "" {
				chosen = &ghRelease{
					TagName:    tag,
					Name:       tag,
					Prerelease: false,
					HTMLURL:    fmt.Sprintf("%s/%s/releases/tag/%s", u.webBase, repo, url.PathEscape(tag)),
				}
				for _, e := range entries {
					if strings.EqualFold(extractTagFromAtomEntry(e), tag) {
						chosen.PublishedAt = strings.TrimSpace(e.Updated)
						chosen.Body = stripHTMLToText(e.Content)
						if strings.TrimSpace(e.Title) != "" {
							chosen.Name = strings.TrimSpace(e.Title)
						}
						break
					}
				}
			}
		}
	}

	if chosen == nil {
		for _, e := range entries {
			tag := extractTagFromAtomEntry(e)
			if tag == "" {
				continue
			}
			isPre := isLikelyPrereleaseTag(tag, e.Title)
			if isPre && !includePrerelease {
				continue
			}
			cand := &ghRelease{
				TagName:     tag,
				Name:        strings.TrimSpace(e.Title),
				Body:        stripHTMLToText(e.Content),
				Prerelease:  isPre,
				HTMLURL:     fmt.Sprintf("%s/%s/releases/tag/%s", u.webBase, repo, url.PathEscape(tag)),
				PublishedAt: strings.TrimSpace(e.Updated),
			}
			if chosen == nil || compareSemver(cand.TagName, chosen.TagName) > 0 {
				chosen = cand
			}
		}
	}
	if chosen == nil {
		return nil, fmt.Errorf("未在 %s 找到匹配版本 (prerelease=%v)", repo, includePrerelease)
	}

	// 2. Discover release assets via expanded_assets (fallback: SHA256SUMS.txt).
	expURL := fmt.Sprintf("%s/%s/releases/expanded_assets/%s", u.webBase, repo, url.PathEscape(chosen.TagName))
	if expBytes, _, err := u.fetchWebURL(ctx, expURL, "text/html"); err == nil {
		chosen.Assets = parseExpandedAssetsHTML(string(expBytes), u.webBase, repo, chosen.TagName)
	}
	if len(chosen.Assets) == 0 {
		sumsURL := fmt.Sprintf("%s/%s/releases/download/%s/SHA256SUMS.txt", u.webBase, repo, url.PathEscape(chosen.TagName))
		if sumsBytes, _, err := u.fetchWebURL(ctx, sumsURL, "text/plain"); err == nil {
			chosen.Assets = parseAssetsFromSHA256Sums(string(sumsBytes), u.webBase, repo, chosen.TagName)
		}
	}
	return chosen, nil
}

func (u *Updater) fetchLatestRelease(ctx context.Context, repo string, includePrerelease bool) (*ghRelease, error) {
	// Skip api.github.com while rate-limited and use zero-quota web endpoints directly.
	u.mu.RLock()
	rateLimited := u.webBase != "" && time.Now().Before(u.apiRateLimitedUntil)
	cached, hasCached := u.apiCache[repo]
	u.mu.RUnlock()

	if rateLimited {
		if rel, err := u.fetchLatestReleaseViaWeb(ctx, repo, includePrerelease); err == nil {
			return rel, nil
		}
	}

	endpoint := fmt.Sprintf("%s/repos/%s/releases?per_page=15", u.apiBase, repo)
	var releases []ghRelease
	var hitRateLimit bool
	var rateResetUntil time.Time
	err := u.doWithFallback(ctx, 18*time.Second, func(cli *http.Client) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "kot-client/"+u.clientVersion)
		if tok := githubAuthToken(); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if hasCached && cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
		resp, err := cli.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotModified && hasCached {
			releases = cached.releases
			return nil
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			bodyStr := strings.TrimSpace(string(body))
			if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
				if resp.Header.Get("X-RateLimit-Remaining") == "0" || strings.Contains(strings.ToLower(bodyStr), "rate limit") {
					hitRateLimit = true
					resetAt := time.Now().Add(15 * time.Minute)
					if rawReset := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")); rawReset != "" {
						if unixSec, perr := strconv.ParseInt(rawReset, 10, 64); perr == nil {
							cand := time.Unix(unixSec, 0)
							if d := time.Until(cand); d >= time.Minute && d <= time.Hour {
								resetAt = cand
							}
						}
					}
					rateResetUntil = resetAt
				}
			}
			return fmt.Errorf("GitHub API HTTP %d: %s", resp.StatusCode, bodyStr)
		}
		var decoded []ghRelease
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&decoded); err != nil {
			return err
		}
		releases = decoded
		if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
			u.mu.Lock()
			if u.apiCache == nil {
				u.apiCache = make(map[string]cachedReleaseList)
			}
			u.apiCache[repo] = cachedReleaseList{etag: etag, releases: decoded}
			u.mu.Unlock()
		}
		return nil
	})
	if err != nil {
		if hitRateLimit && !rateResetUntil.IsZero() {
			u.mu.Lock()
			u.apiRateLimitedUntil = rateResetUntil
			u.mu.Unlock()
			u.logf("GitHub API 触发限流，已自动切换至免限流 Releases 通道 (%s)", repo)
		}
		if u.webBase != "" {
			if rel, webErr := u.fetchLatestReleaseViaWeb(ctx, repo, includePrerelease); webErr == nil {
				return rel, nil
			}
		}
		if hitRateLimit {
			return nil, errors.New("GitHub API 触发限流且备用通道不可达，请稍后重试或配置更新镜像")
		}
		return nil, err
	}
	var best *ghRelease
	for i := range releases {
		r := &releases[i]
		if r.Draft || strings.TrimSpace(r.TagName) == "" {
			continue
		}
		if r.Prerelease && !includePrerelease {
			continue
		}
		if best == nil || compareSemver(r.TagName, best.TagName) > 0 {
			best = r
		}
	}
	if best == nil {
		return nil, fmt.Errorf("未在 %s 找到匹配版本 (prerelease=%v)", repo, includePrerelease)
	}
	return best, nil
}

func selectClientAsset(assets []ghReleaseAsset, plat, arch, androidABI string) (*ghReleaseAsset, *ghReleaseAsset) {
	var checksums *ghReleaseAsset
	for i := range assets {
		if strings.EqualFold(assets[i].Name, "SHA256SUMS.txt") || strings.EqualFold(assets[i].Name, "SHA256SUMS") {
			checksums = &assets[i]
			break
		}
	}
	switch plat {
	case "android":
		var abiTokens []string
		abiLow := strings.ToLower(strings.TrimSpace(androidABI))
		switch {
		case strings.Contains(abiLow, "arm64") || (abiLow == "" && arch == "arm64"):
			abiTokens = []string{"arm64", "aarch64"}
		case strings.Contains(abiLow, "x86_64") || (abiLow == "" && arch == "amd64"):
			abiTokens = []string{"x86_64", "amd64"}
		default:
			abiTokens = []string{arch}
		}
		// Prefer release APK (skip -debug.apk if non-debug exists)
		for _, tok := range abiTokens {
			for i := range assets {
				low := strings.ToLower(assets[i].Name)
				if strings.HasSuffix(low, ".apk") && !strings.Contains(low, "debug") && strings.Contains(low, tok) {
					return &assets[i], checksums
				}
			}
		}
		// Fallback: universal or any non-debug apk
		for i := range assets {
			low := strings.ToLower(assets[i].Name)
			if strings.HasSuffix(low, ".apk") && !strings.Contains(low, "debug") {
				return &assets[i], checksums
			}
		}
		return nil, checksums
	case "windows":
		for i := range assets {
			low := strings.ToLower(assets[i].Name)
			if strings.Contains(low, "windows") && strings.Contains(low, arch) && strings.HasSuffix(low, ".zip") {
				return &assets[i], checksums
			}
		}
		for i := range assets {
			low := strings.ToLower(assets[i].Name)
			if strings.Contains(low, "windows") && strings.HasSuffix(low, ".zip") {
				return &assets[i], checksums
			}
		}
	case "darwin":
		archKeys := []string{arch}
		switch arch {
		case "arm64":
			archKeys = []string{"arm64", "aarch64"}
		case "amd64":
			archKeys = []string{"amd64", "x86_64", "x64"}
		}
		archKeys = append(archKeys, "universal")
		for _, ext := range []string{".tar.gz", ".dmg"} {
			for _, ak := range archKeys {
				for i := range assets {
					low := strings.ToLower(assets[i].Name)
					if (strings.Contains(low, "darwin") || strings.Contains(low, "macos") || strings.HasSuffix(low, ".dmg")) &&
						strings.Contains(low, ak) && strings.HasSuffix(low, ext) {
						return &assets[i], checksums
					}
				}
			}
		}
	default: // linux
		for i := range assets {
			low := strings.ToLower(assets[i].Name)
			if strings.Contains(low, "linux") && strings.Contains(low, arch) && strings.HasSuffix(low, ".tar.gz") {
				return &assets[i], checksums
			}
		}
	}
	return nil, checksums
}

func selectCoreAsset(assets []ghReleaseAsset, plat, arch string) (*ghReleaseAsset, *ghReleaseAsset) {
	var checksums *ghReleaseAsset
	for i := range assets {
		if strings.EqualFold(assets[i].Name, "SHA256SUMS.txt") || strings.EqualFold(assets[i].Name, "SHA256SUMS") {
			checksums = &assets[i]
			break
		}
	}
	if plat == "android" || plat == "ios" {
		return nil, checksums
	}
	var prefs []string
	switch plat {
	case "windows":
		prefs = []string{fmt.Sprintf("kot-windows-%s.zip", arch)}
	case "darwin":
		prefs = []string{
			fmt.Sprintf("kot-darwin-%s.tar.gz", arch),
			fmt.Sprintf("kot-darwin-%s-demo.tar.gz", arch),
		}
	default:
		prefs = []string{
			fmt.Sprintf("kot-%s-%s.tar.gz", plat, arch),
			fmt.Sprintf("kot-%s-%s-lite.tar.gz", plat, arch),
		}
	}
	for _, want := range prefs {
		for i := range assets {
			if strings.EqualFold(assets[i].Name, want) {
				return &assets[i], checksums
			}
		}
	}
	return nil, checksums
}

func parseSHA256Sums(content, filename string) (string, bool) {
	base := filepath.Base(filename)
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if len(sum) == 64 && (strings.EqualFold(name, filename) || strings.EqualFold(filepath.Base(name), base)) {
			return sum, true
		}
	}
	return "", false
}

func applyMirror(rawURL, mirror string) string {
	m := strings.TrimSpace(mirror)
	if m == "" {
		return rawURL
	}
	if !strings.HasSuffix(m, "/") {
		m += "/"
	}
	return m + rawURL
}

// Check queries GitHub Releases for both kot-client and kot core.
func (u *Updater) Check(ctx context.Context, includePrereleaseOverride *bool) (UpdateStatusSnapshot, error) {
	u.opMu.Lock()
	defer u.opMu.Unlock()

	ds := AppSettings{}
	if u.getSettings != nil {
		ds = u.getSettings()
	}
	incPre := ds.IsIncludePrerelease()
	if includePrereleaseOverride != nil {
		incPre = *includePrereleaseOverride
	}

	u.mu.Lock()
	prevState := u.snap.State
	if prevState != "downloading" && prevState != "verifying" && prevState != "applying" {
		u.snap.State = "checking"
		u.snap.Error = ""
		u.snap.Message = "正在检查新版本..."
	}
	u.mu.Unlock()

	var (
		clientRel *ghRelease
		clientErr error
		coreRel   *ghRelease
		coreErr   error
		wg        sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		clientRel, clientErr = u.fetchLatestRelease(ctx, u.clientRepo, incPre)
	}()
	go func() {
		defer wg.Done()
		coreRel, coreErr = u.fetchLatestRelease(ctx, u.coreRepo, incPre)
	}()
	wg.Wait()

	now := time.Now().Format("2006-01-02 15:04:05")
	if clientErr != nil && coreErr != nil {
		errMsg := fmt.Sprintf("检查更新失败: %v", clientErr)
		u.mu.Lock()
		u.snap.State = "error"
		u.snap.Error = errMsg
		u.snap.Message = errMsg
		u.snap.LastChecked = now
		snap := u.snap
		u.mu.Unlock()
		return snap, clientErr
	}

	var clientInfo *UpdateTargetInfo
	if clientRel != nil {
		asset, sums := selectClientAsset(clientRel.Assets, u.platform, u.arch, u.androidABI)
		avail := compareSemver(u.clientVersion, clientRel.TagName) < 0
		ignored := ds.IgnoredVersion != "" && strings.EqualFold(ds.IgnoredVersion, clientRel.TagName)
		clientInfo = &UpdateTargetInfo{
			Target:          "client",
			Repo:            u.clientRepo,
			CurrentVersion:  u.clientVersion,
			LatestVersion:   clientRel.TagName,
			UpdateAvailable: avail,
			Ignored:         ignored,
			Prerelease:      clientRel.Prerelease,
			ReleaseURL:      clientRel.HTMLURL,
			PublishedAt:     clientRel.PublishedAt,
			ReleaseNotes:    strings.TrimSpace(clientRel.Body),
			CanAutoApply:    asset != nil && u.snap.CanSelfUpdateClient,
		}
		if asset != nil {
			clientInfo.AssetName = asset.Name
			clientInfo.AssetURL = asset.BrowserDownloadURL
			clientInfo.AssetSize = asset.Size
		}
		if sums != nil {
			clientInfo.ChecksumsURL = sums.BrowserDownloadURL
		}
	}

	var coreInfo *UpdateTargetInfo
	curCoreVer := RecommendedCoreVersion
	if u.sup != nil {
		if st := u.sup.Status(ds.KotBinaryPath); st.VersionTag != "" {
			curCoreVer = st.VersionTag
		}
	}
	if coreRel != nil {
		asset, sums := selectCoreAsset(coreRel.Assets, u.platform, u.arch)
		avail := compareSemver(curCoreVer, coreRel.TagName) < 0
		coreInfo = &UpdateTargetInfo{
			Target:          "core",
			Repo:            u.coreRepo,
			CurrentVersion:  curCoreVer,
			LatestVersion:   coreRel.TagName,
			UpdateAvailable: avail,
			Prerelease:      coreRel.Prerelease,
			ReleaseURL:      coreRel.HTMLURL,
			PublishedAt:     coreRel.PublishedAt,
			ReleaseNotes:    strings.TrimSpace(coreRel.Body),
			CanAutoApply:    asset != nil && u.snap.CanSelfUpdateCore,
		}
		if asset != nil {
			coreInfo.AssetName = asset.Name
			coreInfo.AssetURL = asset.BrowserDownloadURL
			coreInfo.AssetSize = asset.Size
		}
		if sums != nil {
			coreInfo.ChecksumsURL = sums.BrowserDownloadURL
		}
	}

	hasAny := (clientInfo != nil && clientInfo.UpdateAvailable && !clientInfo.Ignored) ||
		(coreInfo != nil && coreInfo.UpdateAvailable && u.snap.CanSelfUpdateCore)

	u.mu.Lock()
	u.snap.Client = clientInfo
	u.snap.Core = coreInfo
	u.snap.LastChecked = now
	u.snap.Error = ""
	if u.snap.State == "checking" || u.snap.State == "idle" || u.snap.State == "available" || u.snap.State == "error" {
		if hasAny {
			u.snap.State = "available"
			u.snap.Message = "发现可用新版本"
		} else {
			u.snap.State = "idle"
			u.snap.Message = "已是最新版本"
		}
	}
	u.mu.Unlock()

	if clientInfo != nil && clientInfo.UpdateAvailable {
		u.logf("client update available: %s -> %s (%s)", clientInfo.CurrentVersion, clientInfo.LatestVersion, clientInfo.AssetName)
	}
	if coreInfo != nil && coreInfo.UpdateAvailable {
		u.logf("core update available: %s -> %s (%s)", coreInfo.CurrentVersion, coreInfo.LatestVersion, coreInfo.AssetName)
	}
	return u.Status(), nil
}

func (u *Updater) targetInfoLocked(target string) *UpdateTargetInfo {
	if target == "core" {
		return u.snap.Core
	}
	return u.snap.Client
}

// Download fetches and SHA256-verifies the update artifact for target ("client" | "core").
func (u *Updater) Download(ctx context.Context, target string, autoTriggered bool) (UpdateStatusSnapshot, error) {
	if target != "core" {
		target = "client"
	}
	// Ensure release metadata is populated.
	if u.Status().Client == nil && u.Status().Core == nil {
		if _, err := u.Check(ctx, nil); err != nil {
			return u.Status(), err
		}
	}

	u.opMu.Lock()
	defer u.opMu.Unlock()

	u.mu.RLock()
	info := u.targetInfoLocked(target)
	var infoCopy UpdateTargetInfo
	if info != nil {
		infoCopy = *info
	}
	u.mu.RUnlock()

	if info == nil || infoCopy.AssetURL == "" {
		err := fmt.Errorf("未找到当前平台 (%s/%s) 对应的 %s 更新安装包", u.platform, u.arch, target)
		u.setError(err.Error())
		return u.Status(), err
	}

	if err := os.MkdirAll(u.updatesDir(), 0o755); err != nil {
		u.setError(err.Error())
		return u.Status(), err
	}
	safeName := filepath.Base(infoCopy.AssetName)
	dstPath := filepath.Join(u.updatesDir(), safeName)
	partPath := dstPath + ".part"

	ds := AppSettings{}
	if u.getSettings != nil {
		ds = u.getSettings()
	}

	u.mu.Lock()
	u.snap.State = "downloading"
	u.snap.ActiveTarget = target
	u.snap.Progress = 0
	u.snap.DownloadedBytes = 0
	u.snap.TotalBytes = infoCopy.AssetSize
	u.snap.Error = ""
	u.snap.AutoApplyReady = false
	u.snap.Message = fmt.Sprintf("正在下载 %s (%s)...", safeName, infoCopy.LatestVersion)
	u.mu.Unlock()

	// Fetch SHA256SUMS.txt if available in the release.
	var expectedSum string
	if infoCopy.ChecksumsURL != "" {
		sumURLs := u.candidateDownloadURLs(infoCopy.ChecksumsURL, ds.UpdateMirrorURL)
		for _, su := range sumURLs {
			var raw []byte
			err := u.doWithFallback(ctx, 20*time.Second, func(cli *http.Client) error {
				req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, su, nil)
				if rerr != nil {
					return rerr
				}
				req.Header.Set("User-Agent", "kot-client/"+u.clientVersion)
				resp, rerr := cli.Do(req)
				if rerr != nil {
					return rerr
				}
				defer resp.Body.Close()
				if resp.StatusCode < 200 || resp.StatusCode >= 300 {
					return fmt.Errorf("HTTP %d", resp.StatusCode)
				}
				raw, rerr = io.ReadAll(io.LimitReader(resp.Body, 256*1024))
				return rerr
			})
			if err == nil {
				if sum, ok := parseSHA256Sums(string(raw), infoCopy.AssetName); ok {
					expectedSum = sum
				}
				break
			}
		}
	}

	// If already downloaded with matching SHA256, reuse immediately.
	if expectedSum != "" {
		if existingSum, ok := fileSHA256(dstPath); ok && strings.EqualFold(existingSum, expectedSum) {
			u.markReady(target, infoCopy.LatestVersion, dstPath, existingSum, infoCopy.AssetSize, autoTriggered)
			u.logf("reused verified cached update %s (%s)", safeName, infoCopy.LatestVersion)
			return u.Status(), nil
		}
	}

	dlURLs := u.candidateDownloadURLs(infoCopy.AssetURL, ds.UpdateMirrorURL)
	var gotSum string
	var gotBytes int64
	var dlErr error
	for _, du := range dlURLs {
		dlErr = u.doWithFallback(ctx, 6*time.Minute, func(cli *http.Client) error {
			s, n, err := u.streamDownload(ctx, cli, du, partPath, infoCopy.AssetSize)
			if err != nil {
				return err
			}
			gotSum = s
			gotBytes = n
			return nil
		})
		if dlErr == nil {
			break
		}
	}
	if dlErr != nil {
		_ = os.Remove(partPath)
		u.setError(fmt.Sprintf("下载更新失败: %v", dlErr))
		return u.Status(), dlErr
	}

	u.mu.Lock()
	u.snap.State = "verifying"
	u.snap.Progress = 100
	u.snap.Message = "正在校验 SHA256 完整性..."
	u.mu.Unlock()

	if expectedSum != "" && !strings.EqualFold(gotSum, expectedSum) {
		_ = os.Remove(partPath)
		err := fmt.Errorf("SHA256 校验失败（文件可能损坏或被篡改）：期望 %s，实际 %s", expectedSum[:12], gotSum[:12])
		u.setError(err.Error())
		return u.Status(), err
	}

	if err := os.Rename(partPath, dstPath); err != nil {
		_ = os.Remove(partPath)
		u.setError(err.Error())
		return u.Status(), err
	}
	u.markReady(target, infoCopy.LatestVersion, dstPath, gotSum, gotBytes, autoTriggered)
	u.logf("downloaded & verified %s %s (%d bytes, sha256=%s)", target, infoCopy.LatestVersion, gotBytes, gotSum[:12])
	return u.Status(), nil
}

func (u *Updater) candidateDownloadURLs(rawURL, mirror string) []string {
	var out []string
	if strings.TrimSpace(mirror) != "" {
		out = append(out, applyMirror(rawURL, mirror))
	}
	out = append(out, rawURL)
	return out
}

func (u *Updater) streamDownload(ctx context.Context, cli *http.Client, targetURL, partPath string, hintSize int64) (string, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", "kot-client/"+u.clientVersion)
	resp, err := cli.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	total := resp.ContentLength
	if total <= 0 {
		total = hintSize
	}
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	buf := make([]byte, 32*1024)
	var written int64
	lastReport := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > maxUpdaterAssetBytes {
				_ = f.Close()
				return "", 0, fmt.Errorf("更新包超过 %d MiB 上限", maxUpdaterAssetBytes>>20)
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return "", 0, werr
			}
			_, _ = h.Write(buf[:n])
			if time.Since(lastReport) >= 150*time.Millisecond {
				lastReport = time.Now()
				pct := 0
				if total > 0 {
					pct = int((written * 100) / total)
					if pct > 99 {
						pct = 99
					}
				}
				u.mu.Lock()
				u.snap.DownloadedBytes = written
				u.snap.TotalBytes = total
				u.snap.Progress = pct
				u.mu.Unlock()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return "", 0, rerr
		}
	}
	if err := f.Close(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), written, nil
}

func fileSHA256(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func (u *Updater) setError(msg string) {
	u.mu.Lock()
	u.snap.State = "error"
	u.snap.Error = msg
	u.snap.Message = msg
	u.snap.AutoApplyReady = false
	u.mu.Unlock()
}

func (u *Updater) markReady(target, ver, path, sha string, total int64, autoTriggered bool) {
	u.mu.Lock()
	u.snap.State = "ready"
	u.snap.ActiveTarget = target
	u.snap.Progress = 100
	u.snap.DownloadedBytes = total
	u.snap.TotalBytes = total
	u.snap.DownloadedVersion = ver
	u.snap.DownloadedPath = path
	u.snap.DownloadedSHA256 = sha
	u.snap.AutoApplyReady = autoTriggered
	u.snap.Error = ""
	u.snap.Message = fmt.Sprintf("新版本 %s 已下载并校验完成", ver)
	u.mu.Unlock()
}

// Apply installs a previously downloaded (or newly downloaded) update for target ("client" | "core").
func (u *Updater) Apply(ctx context.Context, target string) (ApplyUpdateResult, error) {
	if target != "core" {
		target = "client"
	}
	st := u.Status()
	if st.State != "ready" || st.ActiveTarget != target || st.DownloadedPath == "" {
		if _, err := u.Download(ctx, target, false); err != nil {
			return ApplyUpdateResult{}, err
		}
		st = u.Status()
	}

	u.opMu.Lock()
	defer u.opMu.Unlock()

	if _, err := os.Stat(st.DownloadedPath); err != nil {
		u.setError("更新文件不存在，请重新下载")
		return ApplyUpdateResult{}, err
	}

	u.mu.Lock()
	u.snap.State = "applying"
	u.snap.AutoApplyReady = false
	u.snap.Message = fmt.Sprintf("正在安装 %s %s...", target, st.DownloadedVersion)
	u.mu.Unlock()

	if target == "core" {
		return u.applyCoreUpdate(st)
	}
	return u.applyClientUpdate(st)
}

func (u *Updater) applyCoreUpdate(st UpdateStatusSnapshot) (ApplyUpdateResult, error) {
	if !u.snap.CanSelfUpdateCore || u.sup == nil {
		err := errors.New("当前平台不支持独立更新内核，请直接更新完整客户端")
		u.setError(err.Error())
		return ApplyUpdateResult{}, err
	}
	stageDir := filepath.Join(u.updatesDir(), fmt.Sprintf("core-stage-%d", time.Now().UnixNano()))
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		u.setError(err.Error())
		return ApplyUpdateResult{}, err
	}
	defer os.RemoveAll(stageDir)

	binName := "kot"
	if u.platform == "windows" {
		binName = "kot.exe"
	}
	extracted := filepath.Join(stageDir, binName)
	if err := extractSingleBinaryFromArchive(st.DownloadedPath, []string{binName}, extracted); err != nil {
		u.setError("解压核心失败: " + err.Error())
		return ApplyUpdateResult{}, err
	}

	ds := AppSettings{}
	if u.getSettings != nil {
		ds = u.getSettings()
	}
	wasRunning := u.sup.Status(ds.KotBinaryPath).State == StateRunning
	if wasRunning {
		_ = u.sup.Stop()
	}

	dst := u.sup.ManagedCoreBinaryPath()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		u.setError(err.Error())
		return ApplyUpdateResult{}, err
	}
	if err := installBinaryAtomically(dst, extracted, u.platform); err != nil {
		u.setError("安装新内核失败: " + err.Error())
		return ApplyUpdateResult{}, err
	}
	if u.platform == "windows" {
		_ = copyOptionalWintunFromArchive(st.DownloadedPath, dst)
	}

	// If KotBinaryPath was previously pinned to an older bundled path, clear it so ManagedCoreBinaryPath takes effect.
	if ds.KotBinaryPath != "" && ds.KotBinaryPath != dst && u.saveSettings != nil {
		ds.KotBinaryPath = ""
		_ = u.saveSettings(ds)
	}
	u.sup.ClearVersionCache()

	action := "core_updated"
	msg := fmt.Sprintf("kot 内核已更新至 %s", st.DownloadedVersion)
	if wasRunning {
		if err := u.sup.Start(ds); err != nil {
			u.logf("core updated to %s but restart failed: %v", st.DownloadedVersion, err)
			msg = fmt.Sprintf("kot 内核已更新至 %s，但自动重启失败：%v", st.DownloadedVersion, err)
		} else {
			action = "core_restarted"
			msg = fmt.Sprintf("kot 内核已热更新至 %s 并自动重启", st.DownloadedVersion)
		}
	}

	u.mu.Lock()
	u.snap.State = "applied"
	u.snap.Message = msg
	if u.snap.Core != nil {
		u.snap.Core.CurrentVersion = st.DownloadedVersion
		u.snap.Core.UpdateAvailable = false
	}
	u.mu.Unlock()
	u.logf("%s", msg)
	return ApplyUpdateResult{
		OK:      true,
		Action:  action,
		Target:  "core",
		Version: st.DownloadedVersion,
		Message: msg,
	}, nil
}

func (u *Updater) applyClientUpdate(st UpdateStatusSnapshot) (ApplyUpdateResult, error) {
	if u.platform == "android" {
		u.mu.Lock()
		u.snap.State = "ready"
		u.snap.Message = fmt.Sprintf("APK %s 已就绪，正在调起系统安装器...", st.DownloadedVersion)
		u.mu.Unlock()
		return ApplyUpdateResult{
			OK:      true,
			Action:  "android_install_apk",
			Target:  "client",
			Version: st.DownloadedVersion,
			APKPath: st.DownloadedPath,
			Message: "正在调起 Android 安装器",
		}, nil
	}

	// macOS DMG installer: mount/open in Finder for drag-to-Applications install.
	if u.platform == "darwin" && strings.HasSuffix(strings.ToLower(st.DownloadedPath), ".dmg") {
		_ = exec.Command("open", st.DownloadedPath).Start()
		u.mu.Lock()
		u.snap.State = "applied"
		u.snap.Message = fmt.Sprintf("已打开 %s 安装镜像，请将 kot.app 拖入应用程序文件夹", st.DownloadedVersion)
		u.mu.Unlock()
		return ApplyUpdateResult{
			OK:      true,
			Action:  "macos_open_dmg",
			Target:  "client",
			Version: st.DownloadedVersion,
			Message: "已打开 DMG 镜像，请拖入应用程序完成更新",
		}, nil
	}

	// Desktop self-update (Windows / Linux / macOS)
	stageDir := filepath.Join(u.updatesDir(), fmt.Sprintf("client-stage-%d", time.Now().UnixNano()))
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		u.setError(err.Error())
		return ApplyUpdateResult{}, err
	}
	if err := extractAllFilesFromArchive(st.DownloadedPath, stageDir); err != nil {
		_ = os.RemoveAll(stageDir)
		u.setError("解压客户端更新包失败: " + err.Error())
		return ApplyUpdateResult{}, err
	}

	installDir, launchBin, err := u.resolveDesktopInstallTarget()
	if err != nil {
		_ = os.RemoveAll(stageDir)
		u.setError(err.Error())
		return ApplyUpdateResult{}, err
	}

	// macOS .app bundle in-place replacement (e.g. /Applications/kot.app).
	if u.platform == "darwin" {
		if stagedBundle := findAppBundleRecursive(stageDir); stagedBundle != "" {
			targetBundle := resolveMacOSAppBundle(launchBin)
			if targetBundle != "" {
				if u.sup != nil {
					_ = u.sup.Stop()
				}
				if err := u.spawnMacOSBundleApplyHelper(stagedBundle, stageDir, targetBundle); err != nil {
					u.setError("启动 macOS 自动更新脚本失败: " + err.Error())
					return ApplyUpdateResult{}, err
				}
				u.mu.Lock()
				u.snap.State = "applied"
				u.snap.Message = fmt.Sprintf("正在替换 %s 并重启应用...", st.DownloadedVersion)
				u.mu.Unlock()
				u.logf("spawned macOS .app self-update helper for %s (bundle=%s)", st.DownloadedVersion, targetBundle)
				return ApplyUpdateResult{
					OK:      true,
					Action:  "exit_and_relaunch",
					Target:  "client",
					Version: st.DownloadedVersion,
					Message: "更新脚本已就绪，应用即将重启完成更新",
				}, nil
			}
		}
	}

	// Verify expected executables exist in staging dir before stopping anything.
	appExeName := "kot-client"
	if u.platform == "windows" {
		appExeName = "kot-client.exe"
	}
	stagedApp := findFileRecursive(stageDir, appExeName)
	if stagedApp == "" {
		_ = os.RemoveAll(stageDir)
		err := fmt.Errorf("更新包内未找到 %s", appExeName)
		u.setError(err.Error())
		return ApplyUpdateResult{}, err
	}
	stagedRoot := filepath.Dir(stagedApp)

	if u.sup != nil {
		_ = u.sup.Stop()
	}

	if err := u.spawnDesktopApplyHelper(stagedRoot, installDir, launchBin); err != nil {
		u.setError("启动自动更新脚本失败: " + err.Error())
		return ApplyUpdateResult{}, err
	}

	u.mu.Lock()
	u.snap.State = "applied"
	u.snap.Message = fmt.Sprintf("正在应用 %s 并重启客户端...", st.DownloadedVersion)
	u.mu.Unlock()
	u.logf("spawned desktop self-update helper for %s (installDir=%s)", st.DownloadedVersion, installDir)

	return ApplyUpdateResult{
		OK:      true,
		Action:  "exit_and_relaunch",
		Target:  "client",
		Version: st.DownloadedVersion,
		Message: "更新脚本已就绪，客户端即将重启完成更新",
	}, nil
}

func (u *Updater) resolveDesktopInstallTarget() (installDir string, launchBin string, err error) {
	if u.appBin != "" {
		if resolved, rerr := filepath.EvalSymlinks(u.appBin); rerr == nil {
			launchBin = resolved
		} else {
			launchBin = u.appBin
		}
		installDir = filepath.Dir(launchBin)
		return installDir, launchBin, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("无法定位当前安装目录: %w", err)
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	installDir = filepath.Dir(exe)
	appName := "kot-client"
	if u.platform == "windows" {
		appName = "kot-client.exe"
	}
	launchBin = filepath.Join(installDir, appName)
	return installDir, launchBin, nil
}

func (u *Updater) spawnDesktopApplyHelper(stagedDir, installDir, launchBin string) error {
	ctlPID := os.Getpid()
	appPID := u.appPID

	if u.platform == "windows" {
		scriptPath := filepath.Join(u.updatesDir(), "apply-update.ps1")
		script := buildWindowsUpdateScript(stagedDir, installDir, launchBin, appPID, ctlPID)
		if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
			return err
		}
		cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-WindowStyle", "Hidden", "-File", scriptPath)
		detachProcess(cmd)
		return cmd.Start()
	}

	scriptPath := filepath.Join(u.updatesDir(), "apply-update.sh")
	script := buildUnixUpdateScript(stagedDir, installDir, launchBin, appPID, ctlPID)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		return err
	}
	cmd := exec.Command("/bin/sh", scriptPath)
	detachProcess(cmd)
	return cmd.Start()
}

func resolveMacOSAppBundle(binPath string) string {
	cur := filepath.Clean(strings.TrimSpace(binPath))
	for i := 0; i < 8 && cur != "" && cur != "/" && cur != "."; i++ {
		if strings.HasSuffix(strings.ToLower(cur), ".app") {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

func findAppBundleRecursive(root string) string {
	var found string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".app") {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func (u *Updater) spawnMacOSBundleApplyHelper(stagedBundle, stageRoot, targetBundle string) error {
	ctlPID := os.Getpid()
	appPID := u.appPID
	scriptPath := filepath.Join(u.updatesDir(), "apply-macos-update.sh")
	script := buildMacOSAppUpdateScript(stagedBundle, stageRoot, targetBundle, appPID, ctlPID)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		return err
	}
	cmd := exec.Command("/bin/sh", scriptPath)
	detachProcess(cmd)
	return cmd.Start()
}

func buildMacOSAppUpdateScript(stagedBundle, stageRoot, targetBundle string, appPID, ctlPID int) string {
	return fmt.Sprintf(`#!/bin/sh
set -eu
SRC_APP=%s
STAGE_ROOT=%s
DST_APP=%s
for i in $(seq 1 40); do
  ALIVE=0
  if [ %d -gt 0 ] && kill -0 %d 2>/dev/null; then ALIVE=1; fi
  if [ %d -gt 0 ] && kill -0 %d 2>/dev/null; then ALIVE=1; fi
  [ "$ALIVE" -eq 0 ] && break
  sleep 0.3
done
BAK_APP="${DST_APP}.bak"
rm -rf "$BAK_APP" 2>/dev/null || true
if [ -d "$DST_APP" ]; then
  mv "$DST_APP" "$BAK_APP"
fi
if mv "$SRC_APP" "$DST_APP" 2>/dev/null || cp -R "$SRC_APP" "$DST_APP"; then
  xattr -dr com.apple.quarantine "$DST_APP" 2>/dev/null || true
  chmod +x "$DST_APP/Contents/MacOS/"* "$DST_APP/Contents/Resources/kot" "$DST_APP/Contents/Resources/kotctl" 2>/dev/null || true
  rm -rf "$BAK_APP" 2>/dev/null || true
else
  if [ -d "$BAK_APP" ] && [ ! -d "$DST_APP" ]; then
    mv "$BAK_APP" "$DST_APP" 2>/dev/null || true
  fi
  exit 1
fi
open -n "$DST_APP" >/dev/null 2>&1 || true
rm -rf "$STAGE_ROOT" 2>/dev/null || true
`, shSingleQuote(stagedBundle), shSingleQuote(stageRoot), shSingleQuote(targetBundle), appPID, appPID, ctlPID, ctlPID)
}

func psSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func buildWindowsUpdateScript(stagedDir, installDir, launchBin string, appPID, ctlPID int) string {
	return fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$src = %s
$dst = %s
$launch = %s
$pids = @(%d, %d) | Where-Object { $_ -gt 0 }
for ($i = 0; $i -lt 40; $i++) {
  $alive = $false
  foreach ($p in $pids) {
    if (Get-Process -Id $p -ErrorAction SilentlyContinue) { $alive = $true }
  }
  if (-not $alive) { break }
  Start-Sleep -Milliseconds 300
}
Get-ChildItem -Path $src -File | ForEach-Object {
  $target = Join-Path $dst $_.Name
  $bak = "$target.bak"
  if (Test-Path $target) {
    Copy-Item -Force $target $bak -ErrorAction SilentlyContinue
  }
  for ($r = 0; $r -lt 10; $r++) {
    try {
      Copy-Item -Force $_.FullName $target
      break
    } catch {
      Start-Sleep -Milliseconds 350
    }
  }
}
if (Test-Path $launch) {
  Start-Process -FilePath $launch -WorkingDirectory $dst
}
Remove-Item -Recurse -Force $src -ErrorAction SilentlyContinue
`, psSingleQuote(stagedDir), psSingleQuote(installDir), psSingleQuote(launchBin), appPID, ctlPID)
}

func buildUnixUpdateScript(stagedDir, installDir, launchBin string, appPID, ctlPID int) string {
	return fmt.Sprintf(`#!/bin/sh
set -eu
SRC=%s
DST=%s
LAUNCH=%s
for i in $(seq 1 40); do
  ALIVE=0
  if [ %d -gt 0 ] && kill -0 %d 2>/dev/null; then ALIVE=1; fi
  if [ %d -gt 0 ] && kill -0 %d 2>/dev/null; then ALIVE=1; fi
  [ "$ALIVE" -eq 0 ] && break
  sleep 0.3
done
for f in "$SRC"/*; do
  [ -f "$f" ] || continue
  base="$(basename "$f")"
  target="$DST/$base"
  if [ -f "$target" ]; then
    cp -f "$target" "$target.bak" 2>/dev/null || true
  fi
  cp -f "$f" "$target.new"
  if [ "$base" = "kot-client" ] || [ "$base" = "kotctl" ] || [ "$base" = "kot" ]; then
    chmod 0755 "$target.new"
  fi
  mv -f "$target.new" "$target"
done
if [ -x "$LAUNCH" ]; then
  nohup "$LAUNCH" >/dev/null 2>&1 &
fi
rm -rf "$SRC" 2>/dev/null || true
`, shSingleQuote(stagedDir), shSingleQuote(installDir), shSingleQuote(launchBin), appPID, appPID, ctlPID, ctlPID)
}

func findFileRecursive(root, filename string) string {
	var found string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.EqualFold(d.Name(), filename) {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func extractSingleBinaryFromArchive(archivePath string, wantNames []string, dstPath string) error {
	match := func(p string) bool {
		base := filepath.Base(p)
		for _, w := range wantNames {
			if strings.EqualFold(base, w) {
				return true
			}
		}
		return false
	}
	if strings.HasSuffix(strings.ToLower(archivePath), ".zip") {
		zr, err := zip.OpenReader(archivePath)
		if err != nil {
			return err
		}
		defer zr.Close()
		for _, f := range zr.File {
			if f.FileInfo().IsDir() || !match(f.Name) {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			err = writeCheckedExecutable(rc, dstPath)
			_ = rc.Close()
			return err
		}
		return fmt.Errorf("未在压缩包内找到 %v", wantNames)
	}
	af, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer af.Close()
	gz, err := gzip.NewReader(af)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg || !match(hdr.Name) {
			continue
		}
		return writeCheckedExecutable(tr, dstPath)
	}
	return fmt.Errorf("未在压缩包内找到 %v", wantNames)
}

func writeCheckedExecutable(r io.Reader, dstPath string) error {
	var head [4]byte
	n, err := io.ReadFull(r, head[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	if n < 2 {
		return errors.New("解压的二进制文件为空")
	}
	isELF := n == 4 && bytes.Equal(head[:], []byte{0x7f, 'E', 'L', 'F'})
	isPE := head[0] == 'M' && head[1] == 'Z'
	isMachO := n == 4 && ((head[0] == 0xcf && head[1] == 0xfa) || (head[0] == 0xfe && head[1] == 0xed) || (head[0] == 0xca && head[1] == 0xfe))
	if !isELF && !isPE && !isMachO {
		return fmt.Errorf("解压的文件不是有效的可执行程序 (magic=%x)", head[:n])
	}
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := out.Write(head[:n]); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(r, maxUpdaterAssetBytes)); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	return os.Chmod(dstPath, 0o755)
}

func extractAllFilesFromArchive(archivePath, dstDir string) error {
	cleanRoot := filepath.Clean(dstDir) + string(filepath.Separator)
	safePath := func(name string) (string, error) {
		target := filepath.Clean(filepath.Join(dstDir, name))
		if !strings.HasPrefix(target, cleanRoot) {
			return "", fmt.Errorf("拒绝解压越界路径: %s", name)
		}
		return target, nil
	}

	if strings.HasSuffix(strings.ToLower(archivePath), ".zip") {
		zr, err := zip.OpenReader(archivePath)
		if err != nil {
			return err
		}
		defer zr.Close()
		for _, f := range zr.File {
			target, err := safePath(f.Name)
			if err != nil {
				return err
			}
			if f.FileInfo().IsDir() {
				_ = os.MkdirAll(target, 0o755)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			mode := f.Mode()
			if mode == 0 {
				mode = 0o644
			}
			out, oerr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if oerr != nil {
				_ = rc.Close()
				return oerr
			}
			_, cerr := io.Copy(out, io.LimitReader(rc, maxUpdaterAssetBytes))
			_ = rc.Close()
			if clerr := out.Close(); cerr != nil || clerr != nil {
				if cerr != nil {
					return cerr
				}
				return clerr
			}
		}
		return nil
	}

	af, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer af.Close()
	gz, err := gzip.NewReader(af)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Name == "." || hdr.Name == "./" {
			continue
		}
		target, err := safePath(hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			_ = os.MkdirAll(target, 0o755)
		case tar.TypeSymlink:
			linkTarget := filepath.Clean(filepath.Join(filepath.Dir(target), hdr.Linkname))
			if !strings.HasPrefix(linkTarget, cleanRoot) {
				return fmt.Errorf("拒绝解压越界软链接: %s -> %s", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			out, oerr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if oerr != nil {
				return oerr
			}
			_, cerr := io.Copy(out, io.LimitReader(tr, maxUpdaterAssetBytes))
			if clerr := out.Close(); cerr != nil || clerr != nil {
				if cerr != nil {
					return cerr
				}
				return clerr
			}
		}
	}
	return nil
}

func installBinaryAtomically(dst, src, plat string) error {
	tmp := fmt.Sprintf("%s.new.%d", dst, time.Now().UnixNano())
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		_ = in.Close()
		return err
	}
	_, cerr := io.Copy(out, in)
	_ = in.Close()
	clerr := out.Close()
	if cerr != nil || clerr != nil {
		_ = os.Remove(tmp)
		if cerr != nil {
			return cerr
		}
		return clerr
	}
	_ = os.Chmod(tmp, 0o755)
	if plat == "windows" {
		old := dst + ".old"
		_ = os.Remove(old)
		if _, serr := os.Stat(dst); serr == nil {
			if err := os.Rename(dst, old); err != nil {
				_ = os.Remove(tmp)
				return err
			}
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Rename(old, dst)
			_ = os.Remove(tmp)
			return err
		}
		return nil
	}
	if orig, rerr := os.ReadFile(dst); rerr == nil {
		_ = os.WriteFile(dst+".bak", orig, 0o755)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// StartBackground runs periodic update checks and automatic background downloads/updates.
func (u *Updater) StartBackground(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(8 * time.Second):
		}
		u.runBackgroundCycle(ctx)
		ticker := time.NewTicker(updateCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				u.runBackgroundCycle(ctx)
			}
		}
	}()
}

func (u *Updater) runBackgroundCycle(ctx context.Context) {
	if u.getSettings == nil {
		return
	}
	ds := u.getSettings()
	if !ds.IsAutoCheckUpdate() {
		return
	}
	snap, err := u.Check(ctx, nil)
	if err != nil {
		u.logf("background update check failed: %v", err)
		return
	}
	if !ds.IsAutoUpdate() {
		return
	}
	// Prefer full client update when available and not ignored.
	if snap.Client != nil && snap.Client.UpdateAvailable && !snap.Client.Ignored && snap.Client.CanAutoApply {
		u.logf("auto-update: downloading client %s...", snap.Client.LatestVersion)
		if _, derr := u.Download(ctx, "client", true); derr != nil {
			u.logf("auto-update client download failed: %v", derr)
		}
		return
	}
	// On desktop, hot-update kot core automatically if only core has a newer version.
	if snap.Core != nil && snap.Core.UpdateAvailable && snap.Core.CanAutoApply {
		u.logf("auto-update: downloading & applying kot core %s...", snap.Core.LatestVersion)
		if _, derr := u.Download(ctx, "core", true); derr != nil {
			u.logf("auto-update core download failed: %v", derr)
			return
		}
		if _, aerr := u.Apply(ctx, "core"); aerr != nil {
			u.logf("auto-update core apply failed: %v", aerr)
		}
	}
}
