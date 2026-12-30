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

// DefaultRuleSubscriptions returns the pre-configured Loyalsoldier/clash-rules
// whitelist subscriptions (ordered for optimal kot rule_sets evaluation).
func DefaultRuleSubscriptions() []RuleSubscription {
	const base = "https://raw.githubusercontent.com/Loyalsoldier/clash-rules/release"
	return []RuleSubscription{
		{Tag: "reject", Name: "Loyalsoldier · 广告拦截", URL: base + "/reject.txt", Action: "BLOCK", Enabled: true, DefaultBuilt: true},
		{Tag: "private", Name: "Loyalsoldier · 私有域名", URL: base + "/private.txt", Action: "DIRECT", Enabled: true, DefaultBuilt: true},
		{Tag: "lancidr", Name: "Loyalsoldier · 局域网 IP", URL: base + "/lancidr.txt", Action: "DIRECT", Enabled: true, DefaultBuilt: true},
		{Tag: "direct", Name: "Loyalsoldier · 大陆域名", URL: base + "/direct.txt", Action: "DIRECT", Enabled: true, DefaultBuilt: true},
		{Tag: "cncidr", Name: "Loyalsoldier · 大陆 IP", URL: base + "/cncidr.txt", Action: "DIRECT", Enabled: true, DefaultBuilt: true},
		{Tag: "proxy", Name: "Loyalsoldier · 代理域名", URL: base + "/proxy.txt", Action: "PROXY", Enabled: true, DefaultBuilt: true},
	}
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
	primary, fallback, err := normalizeRuleURL(rawURL)
	if err != nil {
		return nil, "", err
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

func writeCompiledRuleSet(dataDir, tag, content string) (string, error) {
	dir := rulesetsDir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, sanitizeRuleTag(tag)+".list")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, p); err != nil {
		return "", err
	}
	return p, nil
}

// syncRuleSetsFromSubscriptions rebuilds kc.Routing.RuleSets from enabled subscriptions
// whose compiled .list file exists on disk, while preserving any user-managed external rule_sets.
func (s *ControlServer) syncRuleSetsFromSubscriptions(kc *KotConfig, subs []RuleSubscription) {
	dir := filepath.Clean(rulesetsDir(s.dataDir))
	var next []RuleSetConfig
	for _, sub := range subs {
		if !sub.Enabled {
			continue
		}
		p := filepath.Join(dir, sanitizeRuleTag(sub.Tag)+".list")
		fi, err := os.Stat(p)
		if err != nil || fi.Size() == 0 {
			continue
		}
		act := strings.ToUpper(strings.TrimSpace(sub.Action))
		if act != "DIRECT" && act != "BLOCK" && !strings.HasPrefix(act, "PROXY") {
			act = "PROXY"
		}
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
	if sub.Action == "" {
		sub.Action = "PROXY"
	}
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

func (s *ControlServer) handleRuleSubscriptions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		ds := s.Settings()
		kc, _ := s.KotConfig()
		writeJSON(w, http.StatusOK, map[string]any{
			"subscriptions":   ds.RuleSubscriptions,
			"active_rulesets": len(kc.Routing.RuleSets),
		})
	case http.MethodPut:
		var body struct {
			Subscriptions []RuleSubscription `json:"subscriptions"`
			ResetDefault  bool               `json:"reset_default"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		var nextSubs []RuleSubscription
		if body.ResetDefault {
			nextSubs = DefaultRuleSubscriptions()
		} else {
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
				act := strings.ToUpper(strings.TrimSpace(sub.Action))
				if act != "DIRECT" && act != "BLOCK" && !strings.HasPrefix(act, "PROXY") {
					act = "PROXY"
				}
				sub.Tag = tag
				sub.URL = primary
				sub.Action = act
				seen[tag] = true
				nextSubs = append(nextSubs, sub)
			}
		}
		s.mu.Lock()
		s.settings.RuleSubscriptions = nextSubs
		_ = SaveAppSettings(s.dataDir, s.settings)
		kc := s.kotCfg
		s.mu.Unlock()

		s.syncRuleSetsFromSubscriptions(&kc, nextSubs)
		if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"subscriptions":   nextSubs,
			"active_rulesets": len(kc.Routing.RuleSets),
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *ControlServer) handleRuleSubscriptionsUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Tag string `json:"tag"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body)
	targetTag := strings.TrimSpace(body.Tag)
	if targetTag != "" {
		targetTag = sanitizeRuleTag(targetTag)
	}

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
		if sub.Enabled {
			targets = append(targets, i)
		}
	}
	if len(targets) == 0 {
		writeErr(w, http.StatusBadRequest, "没有可更新的规则集订阅")
		return
	}

	results := make([]updResult, len(targets))
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	now := time.Now().Format("2006-01-02 15:04:05")
	for k, idx := range targets {
		wg.Add(1)
		go func(k, idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			sub := subs[idx]
			data, usedURL, err := fetchRemoteRules(r.Context(), sub.URL)
			if err != nil {
				results[k] = updResult{idx: idx, tag: sub.Tag, err: err}
				return
			}
			lines, _ := parseClashDocument(string(data))
			compiled, count, skipped := compileRuleSetEntries(lines)
			if count == 0 {
				results[k] = updResult{idx: idx, tag: sub.Tag, err: errors.New("未解析到有效域名或 CIDR 规则")}
				return
			}
			if _, err := writeCompiledRuleSet(s.dataDir, sub.Tag, compiled); err != nil {
				results[k] = updResult{idx: idx, tag: sub.Tag, err: err}
				return
			}
			results[k] = updResult{idx: idx, tag: sub.Tag, count: count, skipped: skipped, source: usedURL}
		}(k, idx)
	}
	wg.Wait()

	updatedCount := 0
	failed := make([]string, 0)
	for _, res := range results {
		if res.err != nil {
			subs[res.idx].LastError = res.err.Error()
			failed = append(failed, fmt.Sprintf("%s: %s", res.tag, res.err.Error()))
		} else {
			subs[res.idx].EntryCount = res.count
			subs[res.idx].LastUpdated = now
			subs[res.idx].LastError = ""
			updatedCount++
			s.logs.Add("rules", fmt.Sprintf("updated ruleset %s (%d entries) from %s", res.tag, res.count, res.source))
		}
	}

	s.mu.Lock()
	s.settings.RuleSubscriptions = subs
	_ = SaveAppSettings(s.dataDir, s.settings)
	kc := s.kotCfg
	s.mu.Unlock()

	s.syncRuleSetsFromSubscriptions(&kc, subs)
	if updatedCount > 0 {
		if _, err := s.saveAndMaybeReload(kc, s.sup.Status(s.Settings().KotBinaryPath).State == StateRunning); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              updatedCount > 0 || len(failed) == 0,
		"updated":         updatedCount,
		"failed":          failed,
		"subscriptions":   subs,
		"active_rulesets": len(kc.Routing.RuleSets),
	})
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
