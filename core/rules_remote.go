package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	maxRemoteRuleBytes = 20 << 20 // 20 MiB safety limit
	remoteRuleTimeout  = 25 * time.Second
)

var (
	githubBlobRe = regexp.MustCompile(`^https?://github\.com/([^/]+)/([^/]+)/(?:blob|raw)/([^/]+)/(.+)$`)
	rawGHRe      = regexp.MustCompile(`^https?://raw\.githubusercontent\.com/([^/]+)/([^/]+)/([^/]+)/(.+)$`)
	safeTagRe    = regexp.MustCompile(`[^a-z0-9_-]+`)
)

// normalizeRoutingAction normalizes DIRECT / BLOCK / PROXY while preserving
// exact endpoint or @group casing after "PROXY:" (e.g. "PROXY:us-edge-01", "PROXY:@US").
func normalizeRoutingAction(raw string) string {
	s := strings.TrimSpace(raw)
	up := strings.ToUpper(s)
	switch {
	case up == "DIRECT":
		return "DIRECT"
	case up == "BLOCK" || up == "REJECT":
		return "BLOCK"
	case up == "PROXY" || up == "":
		return "PROXY"
	case strings.HasPrefix(up, "PROXY:"):
		target := strings.TrimSpace(s[6:])
		if target == "" {
			return "PROXY"
		}
		return "PROXY:" + target
	default:
		return "PROXY"
	}
}

// DefaultRuleSubscriptions returns the Clash-Verge-style comprehensive open-source
// rule & GeoIP catalog (MetaCubeX AI/GeoIP + blackmatrix7 Streaming/Services + Loyalsoldier CN/Base),
// ordered from highest-priority specific categories down to general fallbacks.
func DefaultRuleSubscriptions() []RuleSubscription {
	const (
		loyal     = "https://raw.githubusercontent.com/Loyalsoldier/clash-rules/release"
		bm7       = "https://raw.githubusercontent.com/blackmatrix7/ios_rule_script/master/rule/Clash"
		metaSite  = "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite"
		metaGeoIP = "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geoip"
	)
	return []RuleSubscription{
		{Tag: "reject", Name: "广告拦截", Category: "base", Icon: "🛡️", URL: loyal + "/reject.txt", Action: "BLOCK", Enabled: true, DefaultBuilt: true},
		{Tag: "private", Name: "私有与局域网域名", Category: "base", Icon: "🏠", URL: loyal + "/private.txt", Action: "DIRECT", Enabled: true, DefaultBuilt: true},
		{Tag: "lancidr", Name: "GeoIP · 局域网 / 保留 IP", Category: "geoip", Icon: "🌍", URL: metaGeoIP + "/private.list", Action: "DIRECT", Enabled: true, DefaultBuilt: true},

		{Tag: "ai", Name: "AI 服务 (ChatGPT / Claude / Gemini / Cursor)", Category: "ai", Icon: "🤖", URL: metaSite + "/category-ai-!cn.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},

		{Tag: "youtube", Name: "YouTube", Category: "streaming", Icon: "▶️", URL: bm7 + "/YouTube/YouTube.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "netflix", Name: "Netflix", Category: "streaming", Icon: "🎬", URL: bm7 + "/Netflix/Netflix.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "disney", Name: "Disney+", Category: "streaming", Icon: "🏰", URL: bm7 + "/Disney/Disney.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "tiktok", Name: "TikTok", Category: "streaming", Icon: "🎵", URL: bm7 + "/TikTok/TikTok.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "spotify", Name: "Spotify", Category: "streaming", Icon: "🎧", URL: bm7 + "/Spotify/Spotify.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "streaming", Name: "国际流媒体合集 (HBO / Hulu / Prime / Twitch)", Category: "streaming", Icon: "📺", URL: bm7 + "/GlobalMedia/GlobalMedia.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "bilibili", Name: "哔哩哔哩 (支持切港台解锁番剧)", Category: "streaming", Icon: "📺", URL: bm7 + "/BiliBili/BiliBili.list", Action: "DIRECT", Enabled: true, DefaultBuilt: true},

		{Tag: "telegram", Name: "Telegram", Category: "service", Icon: "✈️", URL: bm7 + "/Telegram/Telegram.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "github", Name: "GitHub / 开发者", Category: "service", Icon: "💻", URL: bm7 + "/GitHub/GitHub.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "google", Name: "Google 服务", Category: "service", Icon: "🔍", URL: bm7 + "/Google/Google.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "microsoft", Name: "Microsoft / OneDrive", Category: "service", Icon: "🪟", URL: bm7 + "/Microsoft/Microsoft.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "apple", Name: "Apple / iCloud", Category: "service", Icon: "🍎", URL: bm7 + "/Apple/Apple.list", Action: "DIRECT", Enabled: true, DefaultBuilt: true},

		{Tag: "geoip-telegram", Name: "GeoIP · Telegram IP 段", Category: "geoip", Icon: "🌍", URL: metaGeoIP + "/telegram.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "geoip-netflix", Name: "GeoIP · Netflix IP 段", Category: "geoip", Icon: "🌍", URL: metaGeoIP + "/netflix.list", Action: "PROXY", Enabled: true, DefaultBuilt: true},
		{Tag: "geoip-cloudflare", Name: "GeoIP · Cloudflare IP 段", Category: "geoip", Icon: "🌍", URL: metaGeoIP + "/cloudflare.list", Action: "PROXY", Enabled: false, DefaultBuilt: true},

		{Tag: "direct", Name: "中国大陆域名", Category: "base", Icon: "🇨🇳", URL: loyal + "/direct.txt", Action: "DIRECT", Enabled: true, DefaultBuilt: true},
		{Tag: "cncidr", Name: "GeoIP · 中国大陆 IP (CN)", Category: "geoip", Icon: "🌍", URL: metaGeoIP + "/cn.list", Action: "DIRECT", Enabled: true, DefaultBuilt: true},
		{Tag: "proxy", Name: "海外代理域名 (兜底)", Category: "base", Icon: "🌐", URL: loyal + "/proxy.txt", Action: "PROXY", Enabled: true, DefaultBuilt: true},
	}
}

// mergeDefaultRuleCatalog upgrades an older subscription list to the latest Clash-Verge
// catalog while preserving all user-edited actions, URLs, enabled flags, and custom entries.
func mergeDefaultRuleCatalog(existing []RuleSubscription) []RuleSubscription {
	defs := DefaultRuleSubscriptions()
	byTag := make(map[string]RuleSubscription, len(existing))
	for _, sub := range existing {
		t := sanitizeRuleTag(sub.Tag)
		sub.Tag = t
		sub.Action = normalizeRoutingAction(sub.Action)
		byTag[t] = sub
	}
	used := make(map[string]bool, len(defs))
	out := make([]RuleSubscription, 0, len(defs)+len(existing))
	for _, d := range defs {
		if prev, ok := byTag[d.Tag]; ok {
			if prev.Category == "" || (d.Category == "geoip" && prev.Category == "base") {
				prev.Category = d.Category
			}
			if prev.Icon == "" || d.Category == "geoip" {
				prev.Icon = d.Icon
			}
			if prev.Name == "" {
				prev.Name = d.Name
			}
			out = append(out, prev)
		} else {
			out = append(out, d)
		}
		used[d.Tag] = true
	}
	for _, sub := range existing {
		t := sanitizeRuleTag(sub.Tag)
		if !used[t] {
			sub.Tag = t
			if sub.Category == "" {
				sub.Category = "custom"
			}
			sub.Action = normalizeRoutingAction(sub.Action)
			out = append(out, sub)
		}
	}
	return out
}

func rulesetsDir(dataDir string) string {
	return filepath.Join(dataDir, "rulesets")
}

func sanitizeRuleTag(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = safeTagRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if s == "" {
		return "clash-rules"
	}
	if len(s) > 48 {
		s = s[:48]
	}
	return s
}

func inferTagFromURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "clash-rules"
	}
	base := path.Base(u.Path)
	ext := path.Ext(base)
	if ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	return sanitizeRuleTag(base)
}

// normalizeRuleURL validates an HTTP(S) URL, converts github.com blob/raw links
// to raw.githubusercontent.com, and provides a jsDelivr mirror fallback URL.
func normalizeRuleURL(raw string) (primary string, fallback string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("规则 URL 不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", fmt.Errorf("无效的规则 URL（仅支持 http/https）: %s", raw)
	}
	primary = u.String()
	if m := githubBlobRe.FindStringSubmatch(primary); len(m) == 5 {
		primary = fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s", m[1], m[2], m[3], m[4])
	}
	if m := rawGHRe.FindStringSubmatch(primary); len(m) == 5 {
		fallback = fmt.Sprintf("https://cdn.jsdelivr.net/gh/%s/%s@%s/%s", m[1], m[2], m[3], m[4])
	}
	return primary, fallback, nil
}

func fetchURLBytes(ctx context.Context, client *http.Client, target string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "kot-client/0.3 (+https://github.com/filefox/kot-client)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteRuleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRemoteRuleBytes {
		return nil, fmt.Errorf("规则文件超过 %d MB 上限", maxRemoteRuleBytes>>20)
	}
	return data, nil
}

func fetchRemoteRules(ctx context.Context, rawURL string) ([]byte, string, error) {
	return fetchRemoteRulesWithProxy(ctx, rawURL, "")
}

func fetchRemoteRulesWithProxy(ctx context.Context, rawURL, proxyAddr string) ([]byte, string, error) {
	primary, fallback, err := normalizeRuleURL(rawURL)
	if err != nil {
		return nil, "", err
	}
	if p := strings.TrimSpace(proxyAddr); p != "" {
		if pu, perr := url.Parse("http://" + strings.TrimPrefix(strings.TrimPrefix(p, "http://"), "https://")); perr == nil {
			pcli := &http.Client{
				Timeout:   remoteRuleTimeout,
				Transport: &http.Transport{Proxy: http.ProxyURL(pu)},
			}
			if data, derr := fetchURLBytes(ctx, pcli, primary); derr == nil {
				return data, primary + " (via proxy)", nil
			}
		}
	}
	client := &http.Client{Timeout: remoteRuleTimeout}
	data, err := fetchURLBytes(ctx, client, primary)
	if err == nil {
		return data, primary, nil
	}
	if fallback == "" {
		return nil, "", fmt.Errorf("下载失败 (%s): %w", primary, err)
	}
	data2, err2 := fetchURLBytes(ctx, client, fallback)
	if err2 == nil {
		return data2, fallback, nil
	}
	return nil, "", fmt.Errorf("下载失败（直连: %v；jsDelivr 镜像: %v）", err, err2)
}

// parseClashDocument parses either Clash YAML `rules:`, rule-provider `payload:`,
// or plain-text rule lines, returning the format kind ("payload" | "rules" | "text").
func parseClashDocument(text string) (lines []string, kind string) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(text, "\xef\xbb\xbf"))
	if trimmed == "" {
		return nil, "text"
	}
	var doc struct {
		Rules   []string `yaml:"rules"`
		Payload []string `yaml:"payload"`
	}
	if strings.Contains(trimmed, "rules:") || strings.Contains(trimmed, "payload:") {
		if err := yaml.Unmarshal([]byte(trimmed), &doc); err == nil {
			if len(doc.Rules) > 0 {
				return doc.Rules, "rules"
			}
			if len(doc.Payload) > 0 {
				return doc.Payload, "payload"
			}
		}
	}
	return parseClashRuleLines(trimmed), "text"
}

// compileRuleSetEntries converts Clash payload/list lines into kot's plain-text
// rule_set format (DOMAIN / DOMAIN-SUFFIX / DOMAIN-KEYWORD / IP-CIDR / IP-CIDR6).
func compileRuleSetEntries(lines []string) (content string, count int, skipped int) {
	var b strings.Builder
	seen := make(map[string]bool, len(lines))
	add := func(line string) {
		k := strings.ToLower(line)
		if seen[k] {
			return
		}
		seen[k] = true
		b.WriteString(line)
		b.WriteByte('\n')
		count++
	}
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "//") {
			continue
		}
		l = strings.Trim(l, `"'`)
		if !strings.Contains(l, ",") {
			if strings.Contains(l, "/") {
				if _, _, err := net.ParseCIDR(l); err == nil {
					if strings.Contains(l, ":") {
						add("IP-CIDR6," + l)
					} else {
						add("IP-CIDR," + l)
					}
					continue
				}
				skipped++
				continue
			}
			d := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(l, "+."), "*."), "."))
			if strings.Contains(d, ".") && !strings.ContainsAny(d, " /\\:") {
				add("DOMAIN-SUFFIX," + d)
			} else {
				skipped++
			}
			continue
		}
		parts := strings.Split(l, ",")
		typ := strings.ToUpper(strings.TrimSpace(parts[0]))
		if len(parts) < 2 {
			skipped++
			continue
		}
		val := strings.TrimSpace(parts[1])
		switch typ {
		case "DOMAIN", "FULL":
			if val != "" {
				add("DOMAIN," + strings.ToLower(val))
			} else {
				skipped++
			}
		case "DOMAIN-SUFFIX", "SUFFIX":
			d := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(val, "+."), "."))
			if d != "" {
				add("DOMAIN-SUFFIX," + d)
			} else {
				skipped++
			}
		case "DOMAIN-KEYWORD", "KEYWORD":
			if val != "" {
				add("DOMAIN-KEYWORD," + strings.ToLower(val))
			} else {
				skipped++
			}
		case "IP-CIDR", "IP-CIDR6", "CIDR":
			if _, _, err := net.ParseCIDR(val); err == nil {
				if strings.Contains(val, ":") {
					add("IP-CIDR6," + val)
				} else {
					add("IP-CIDR," + val)
				}
			} else {
				skipped++
			}
		default:
			skipped++
		}
	}
	return b.String(), count, skipped
}

func isSRSBinary(data []byte) bool {
	return len(data) >= 5 && data[0] == 'S' && data[1] == 'R' && data[2] == 'S' && data[3] >= 1 && data[3] <= 3
}

func writeCompiledRuleSet(dataDir, tag, content string) (string, error) {
	dir := rulesetsDir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	t := sanitizeRuleTag(tag)
	p := filepath.Join(dir, t+".list")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, p); err != nil {
		return "", err
	}
	_ = os.Remove(filepath.Join(dir, t+".srs"))
	return p, nil
}

func writeRawSRSRuleSet(dataDir, tag string, raw []byte) (string, error) {
	dir := rulesetsDir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	t := sanitizeRuleTag(tag)
	p := filepath.Join(dir, t+".srs")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, p); err != nil {
		return "", err
	}
	_ = os.Remove(filepath.Join(dir, t+".list"))
	return p, nil
}

func resolveCompiledRuleSetPath(dataDir, tag string) string {
	dir := filepath.Clean(rulesetsDir(dataDir))
	t := sanitizeRuleTag(tag)
	for _, ext := range []string{".srs", ".list"} {
		p := filepath.Join(dir, t+ext)
		if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
			return p
		}
	}
	return ""
}

// syncRuleSetsFromSubscriptions rebuilds kc.Routing.RuleSets from enabled subscriptions
// whose compiled .srs or .list file exists on disk, while preserving any user-managed external rule_sets.
func (s *ControlServer) syncRuleSetsFromSubscriptions(kc *KotConfig, subs []RuleSubscription) {
	dir := filepath.Clean(rulesetsDir(s.dataDir))
	var next []RuleSetConfig
	for _, sub := range subs {
		if !sub.Enabled {
			continue
		}
		p := resolveCompiledRuleSetPath(s.dataDir, sub.Tag)
		if p == "" {
			continue
		}
		act := normalizeRoutingAction(sub.Action)
		next = append(next, RuleSetConfig{
			Tag:    sanitizeRuleTag(sub.Tag),
			Path:   p,
			Action: act,
		})
	}
	for _, existing := range kc.Routing.RuleSets {
		cleanP := filepath.Clean(existing.Path)
		if !strings.HasPrefix(cleanP, dir+string(filepath.Separator)) {
			next = append(next, existing)
		}
	}
	kc.Routing.RuleSets = next
}

func (s *ControlServer) upsertRuleSubscription(sub RuleSubscription) AppSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub.Tag = sanitizeRuleTag(sub.Tag)
	sub.Action = normalizeRoutingAction(sub.Action)
	found := false
	for i := range s.settings.RuleSubscriptions {
		if sanitizeRuleTag(s.settings.RuleSubscriptions[i].Tag) == sub.Tag {
			s.settings.RuleSubscriptions[i] = sub
			found = true
			break
		}
	}
	if !found {
		s.settings.RuleSubscriptions = append(s.settings.RuleSubscriptions, sub)
	}
	_ = SaveAppSettings(s.dataDir, s.settings)
	return s.settings
}

func buildRuleSubscriptionsPayload(ds AppSettings, activeRuleSets int) map[string]any {
	geoipCount := 0
	geoipLast := ""
	for _, sub := range ds.RuleSubscriptions {
		if strings.EqualFold(sub.Category, "geoip") && sub.Enabled {
			geoipCount++
			if sub.LastUpdated != "" && sub.LastUpdated != "内置精简库" && sub.LastUpdated > geoipLast {
				geoipLast = sub.LastUpdated
			}
		}
	}
	nextAuto := ""
	if ds.IsAutoUpdateRulesEnabled() {
		iv := time.Duration(ds.EffectiveRuleUpdateIntervalHours()) * time.Hour
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", ds.RulesLastAutoUpdate, time.Local); err == nil {
			nextAuto = t.Add(iv).Format("2006-01-02 15:04:05")
		} else {
			nextAuto = "启动后自动检查"
		}
	}
	return map[string]any{
		"subscriptions":              ds.RuleSubscriptions,
		"active_rulesets":            activeRuleSets,
		"auto_update_rules":          ds.IsAutoUpdateRulesEnabled(),
		"rule_update_interval_hours": ds.EffectiveRuleUpdateIntervalHours(),
		"rules_last_auto_update":     ds.RulesLastAutoUpdate,
		"rules_next_auto_update":     nextAuto,
		"geoip_count":                geoipCount,
		"geoip_last_updated":         geoipLast,
	}
}

func (s *ControlServer) handleRuleSubscriptions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		ds := s.Settings()
		kc, _ := s.KotConfig()
		writeJSON(w, http.StatusOK, buildRuleSubscriptionsPayload(ds, len(kc.Routing.RuleSets)))
	case http.MethodPut:
		var body struct {
			Subscriptions           []RuleSubscription `json:"subscriptions"`
			ResetDefault            bool               `json:"reset_default"`
			AutoUpdateRules         *bool              `json:"auto_update_rules"`
			RuleUpdateIntervalHours *int               `json:"rule_update_interval_hours"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.mu.Lock()
		nextSubs := append([]RuleSubscription(nil), s.settings.RuleSubscriptions...)
		s.mu.Unlock()

		subsChanged := false
		if body.ResetDefault {
			nextSubs = DefaultRuleSubscriptions()
			ensureSeededRuleSets(s.dataDir, nextSubs)
			subsChanged = true
		} else if body.Subscriptions != nil {
			seen := make(map[string]bool, len(body.Subscriptions))
			nextSubs = make([]RuleSubscription, 0, len(body.Subscriptions))
			for _, sub := range body.Subscriptions {
				tag := sanitizeRuleTag(sub.Tag)
				if seen[tag] {
					continue
				}
				primary, _, err := normalizeRuleURL(sub.URL)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				sub.Tag = tag
				sub.URL = primary
				sub.Action = normalizeRoutingAction(sub.Action)
				seen[tag] = true
				nextSubs = append(nextSubs, sub)
			}
			ensureSeededRuleSets(s.dataDir, nextSubs)
			subsChanged = true
		}
		s.mu.Lock()
		if subsChanged {
			s.settings.RuleSubscriptions = nextSubs
			s.settings.RuleCatalogVersion = currentRuleCatalogVersion
		}
		if body.AutoUpdateRules != nil {
			v := *body.AutoUpdateRules
			s.settings.AutoUpdateRules = &v
		}
		if body.RuleUpdateIntervalHours != nil {
			s.settings.RuleUpdateIntervalHours = *body.RuleUpdateIntervalHours
			s.settings.RuleUpdateIntervalHours = s.settings.EffectiveRuleUpdateIntervalHours()
		}
		_ = SaveAppSettings(s.dataDir, s.settings)
		ds := s.settings
		kc := s.kotCfg
		s.mu.Unlock()

		if subsChanged {
			s.syncRuleSetsFromSubscriptions(&kc, nextSubs)
			if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		resp := buildRuleSubscriptionsPayload(ds, len(kc.Routing.RuleSets))
		resp["ok"] = true
		writeJSON(w, http.StatusOK, resp)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *ControlServer) updateRuleSubscriptions(ctx context.Context, targetTag, targetCategory string, isAuto bool) (updatedCount int, failed []string, activeRuleSets int, ds AppSettings, err error) {
	if targetTag != "" {
		targetTag = sanitizeRuleTag(targetTag)
	}
	targetCategory = strings.ToLower(strings.TrimSpace(targetCategory))

	s.mu.RLock()
	subs := append([]RuleSubscription(nil), s.settings.RuleSubscriptions...)
	s.mu.RUnlock()

	type updResult struct {
		idx     int
		tag     string
		count   int
		skipped int
		source  string
		err     error
	}
	var targets []int
	for i, sub := range subs {
		if targetTag != "" {
			if sanitizeRuleTag(sub.Tag) == targetTag {
				targets = append(targets, i)
			}
			continue
		}
		if targetCategory != "" {
			if strings.EqualFold(strings.TrimSpace(sub.Category), targetCategory) && sub.Enabled {
				targets = append(targets, i)
			}
			continue
		}
		if sub.Enabled {
			targets = append(targets, i)
		}
	}
	if len(targets) == 0 {
		return 0, nil, 0, s.Settings(), errors.New("没有可更新的规则集或 GeoIP 订阅")
	}

	proxyAddr := ""
	if s.sup != nil && s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning {
		kc, _ := s.KotConfig()
		proxyAddr = s.sup.ActualMixedListen(kc.Mixed.Listen)
		if host, port, perr := net.SplitHostPort(proxyAddr); perr == nil && (host == "" || host == "0.0.0.0" || host == "::") {
			proxyAddr = net.JoinHostPort("127.0.0.1", port)
		}
	}

	results := make([]updResult, len(targets))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	now := time.Now().Format("2006-01-02 15:04:05")
	for k, idx := range targets {
		wg.Add(1)
		go func(k, idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			sub := subs[idx]
			data, usedURL, ferr := fetchRemoteRulesWithProxy(ctx, sub.URL, proxyAddr)
			if ferr != nil {
				results[k] = updResult{idx: idx, tag: sub.Tag, err: ferr}
				return
			}
			if isSRSBinary(data) {
				if _, werr := writeRawSRSRuleSet(s.dataDir, sub.Tag, data); werr != nil {
					results[k] = updResult{idx: idx, tag: sub.Tag, err: werr}
					return
				}
				results[k] = updResult{idx: idx, tag: sub.Tag, count: len(data), source: usedURL + " (SRS)"}
				return
			}
			lines, _ := parseClashDocument(string(data))
			compiled, count, skipped := compileRuleSetEntries(lines)
			if count == 0 {
				results[k] = updResult{idx: idx, tag: sub.Tag, err: errors.New("未解析到有效域名或 CIDR 规则")}
				return
			}
			if _, werr := writeCompiledRuleSet(s.dataDir, sub.Tag, compiled); werr != nil {
				results[k] = updResult{idx: idx, tag: sub.Tag, err: werr}
				return
			}
			results[k] = updResult{idx: idx, tag: sub.Tag, count: count, skipped: skipped, source: usedURL}
		}(k, idx)
	}
	wg.Wait()

	failed = make([]string, 0)
	for _, res := range results {
		if res.err != nil {
			subs[res.idx].LastError = res.err.Error()
			failed = append(failed, fmt.Sprintf("%s: %s", res.tag, res.err.Error()))
		} else {
			subs[res.idx].EntryCount = res.count
			subs[res.idx].LastUpdated = now
			subs[res.idx].LastError = ""
			updatedCount++
			prefix := ""
			if isAuto {
				prefix = "[auto] "
			}
			s.logs.Add("rules", fmt.Sprintf("%supdated ruleset %s (%d entries) from %s", prefix, res.tag, res.count, res.source))
		}
	}

	s.mu.Lock()
	s.settings.RuleSubscriptions = subs
	if updatedCount > 0 && targetTag == "" && targetCategory == "" {
		s.settings.RulesLastAutoUpdate = now
	}
	_ = SaveAppSettings(s.dataDir, s.settings)
	ds = s.settings
	kc := s.kotCfg
	s.mu.Unlock()

	s.syncRuleSetsFromSubscriptions(&kc, subs)
	if updatedCount > 0 {
		if _, serr := s.saveAndMaybeReload(kc, s.sup != nil && s.sup.Status(ds.KotBinaryPath).State == StateRunning); serr != nil {
			return updatedCount, failed, len(kc.Routing.RuleSets), ds, serr
		}
	}
	return updatedCount, failed, len(kc.Routing.RuleSets), ds, nil
}

func (s *ControlServer) handleRuleSubscriptionsUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Tag      string `json:"tag"`
		Category string `json:"category"` // optional: e.g. "geoip" | "ai" | "streaming"
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body)
	updatedCount, failed, activeRuleSets, ds, err := s.updateRuleSubscriptions(r.Context(), body.Tag, body.Category, false)
	if err != nil {
		if updatedCount == 0 && len(failed) == 0 {
			writeErr(w, http.StatusBadRequest, err.Error())
		} else {
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	resp := buildRuleSubscriptionsPayload(ds, activeRuleSets)
	resp["ok"] = updatedCount > 0 || len(failed) == 0
	resp["updated"] = updatedCount
	resp["failed"] = failed
	writeJSON(w, http.StatusOK, resp)
}

func shouldRunRuleAutoUpdate(ds AppSettings, now time.Time) bool {
	if !ds.IsAutoUpdateRulesEnabled() {
		return false
	}
	hasEnabled := false
	hasSeedOnly := false
	for _, sub := range ds.RuleSubscriptions {
		if !sub.Enabled {
			continue
		}
		hasEnabled = true
		if sub.LastUpdated == "" || sub.LastUpdated == "内置精简库" {
			hasSeedOnly = true
		}
	}
	if !hasEnabled {
		return false
	}
	if ds.RulesLastAutoUpdate == "" {
		return true
	}
	last, err := time.ParseInLocation("2006-01-02 15:04:05", ds.RulesLastAutoUpdate, time.Local)
	if err != nil {
		return true
	}
	interval := time.Duration(ds.EffectiveRuleUpdateIntervalHours()) * time.Hour
	if hasSeedOnly && now.Sub(last) >= time.Hour {
		return true
	}
	return now.Sub(last) >= interval
}

// StartRuleAutoUpdater runs a lightweight background scheduler that keeps enabled
// Clash rule sets and GeoIP databases up to date automatically at the configured interval.
func (s *ControlServer) StartRuleAutoUpdater(ctx context.Context) {
	go func() {
		// Wait briefly after boot so kot core (if auto-started) can connect first.
		select {
		case <-ctx.Done():
			return
		case <-time.After(25 * time.Second):
		}
		runOnce := func() {
			ds := s.Settings()
			if !shouldRunRuleAutoUpdate(ds, time.Now()) {
				return
			}
			uctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			updated, failed, _, _, _ := s.updateRuleSubscriptions(uctx, "", "", true)
			if updated > 0 {
				s.logs.Add("rules", fmt.Sprintf("[auto] 自动更新完成：%d 个规则/GeoIP 已刷新（失败 %d）", updated, len(failed)))
			}
		}
		runOnce()
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runOnce()
			}
		}
	}()
}

func splitMixedRulesByAction(lines []string, epNames map[string]string, fallback string) (buckets map[string][]string, skipped int) {
	buckets = map[string][]string{}
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		parts := strings.Split(l, ",")
		if len(parts) < 3 {
			skipped++
			continue
		}
		typ := strings.ToUpper(strings.TrimSpace(parts[0]))
		val := strings.TrimSpace(parts[1])
		act := mapClashAction(parts[2], epNames, fallback)
		switch typ {
		case "DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD":
			buckets[act] = append(buckets[act], fmt.Sprintf("%s,%s", typ, strings.ToLower(val)))
		case "IP-CIDR", "IP-CIDR6":
			if _, _, err := net.ParseCIDR(val); err != nil {
				skipped++
				continue
			}
			buckets[act] = append(buckets[act], fmt.Sprintf("%s,%s", typ, val))
		default:
			skipped++
		}
	}
	return buckets, skipped
}

func formatRuleBucketName(base, act string) string {
	suffix := strings.ToLower(strings.ReplaceAll(act, ":", "-"))
	return sanitizeRuleTag(base + "-" + suffix)
}

func validPortString(v string) bool {
	pn, err := strconv.Atoi(strings.TrimSpace(v))
	return err == nil && pn >= 1 && pn <= 65535
}
