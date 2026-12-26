// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package proxy

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type BlockedListProvider interface {
	ResolveCountry(ctx context.Context) (string, error)
	FetchBlockedDomains(ctx context.Context, country string) ([]string, error)
}

type HTTPBlockedListProvider struct {
	Client          *http.Client
	CountryURL      string
	ListURLTemplate string
}

// DefaultCountryAPIURL is the project-controlled geo endpoint. It replaces
// the previous third-party services (geojs.io, ipapi.co, ip-api.com over
// plain HTTP) that leaked the user's real IP to outside providers.
const DefaultCountryAPIURL = "https://result-proxy.ru/countryAPI/api.php"

func NewHTTPBlockedListProvider() *HTTPBlockedListProvider {
	apiURL := strings.TrimSpace(os.Getenv("RESULTPROXY_COUNTRY_API_URL"))
	if apiURL == "" {
		apiURL = DefaultCountryAPIURL
	}
	return &HTTPBlockedListProvider{
		Client:          &http.Client{Timeout: 20 * time.Second},
		CountryURL:      apiURL,
		ListURLTemplate: strings.TrimSpace(os.Getenv("RESULTPROXY_BLOCKED_LIST_URL_TEMPLATE")),
	}
}

func (p *HTTPBlockedListProvider) ResolveCountry(ctx context.Context) (string, error) {
	endpoints := p.countryEndpoints()
	var lastErr error
	for _, endpoint := range endpoints {
		country, err := p.resolveCountryFromEndpoint(ctx, endpoint)
		if err == nil && len(country) == 2 {
			return country, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", fmt.Errorf("country resolution failed")
}

func (p *HTTPBlockedListProvider) FetchBlockedDomains(ctx context.Context, country string) ([]string, error) {
	country = strings.ToLower(strings.TrimSpace(country))
	if country == "" {
		return nil, fmt.Errorf("country is empty")
	}
	templates := p.sourceTemplates(country)
	if len(templates) == 0 {
		return nil, fmt.Errorf("list sources are empty")
	}
	merged := make([]string, 0, 2048)
	var lastErr error
	for _, tpl := range templates {
		u := strings.ReplaceAll(strings.TrimSpace(tpl), "{country}", country)
		if u == "" {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		resp, err := p.client().Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("list service http %d: %s", resp.StatusCode, u)
			resp.Body.Close()
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		domains := parseDomainPayload(body)
		if len(domains) == 0 {
			lastErr = fmt.Errorf("empty domain list: %s", u)
			continue
		}
		merged = append(merged, domains...)
	}
	merged = compressDomainSuffixes(normalizeDomains(merged))
	if len(merged) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("empty domain list")
	}
	// If multiple sources are configured (e.g. RU registry lists + small
	// per-service lists) and one or more failed leaving only a tiny fragment
	// (< 1000 domains), treat the fetch as failed rather than overwriting a
	// full cached list or bundled seed with a partial ~100-domain subset.
	const minPartialMultiSourceDomains = 1000
	if len(templates) > 1 && lastErr != nil && len(merged) < minPartialMultiSourceDomains {
		return nil, fmt.Errorf("partial domain list (%d domains): %w", len(merged), lastErr)
	}
	return merged, nil
}

func (p *HTTPBlockedListProvider) client() *http.Client {
	if p.Client != nil {
		return p.Client
	}
	return &http.Client{Timeout: 20 * time.Second}
}

type BlockedDomainsCache struct {
	Country   string   `json:"country"`
	UpdatedAt int64    `json:"updatedAt"`
	Source    string   `json:"source"`
	Domains   []string `json:"domains"`
}

func LoadBlockedDomainsCache(path string) (BlockedDomainsCache, error) {
	var out BlockedDomainsCache
	data, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, err
	}
	out.Domains = normalizeDomains(out.Domains)
	if len(out.Domains) == 0 {
		return out, fmt.Errorf("cache is empty")
	}
	return out, nil
}

func SaveBlockedDomainsCache(path string, cache BlockedDomainsCache) error {
	cache.Domains = normalizeDomains(cache.Domains)
	if len(cache.Domains) == 0 {
		return fmt.Errorf("domains are empty")
	}
	if cache.UpdatedAt == 0 {
		cache.UpdatedAt = time.Now().Unix()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	payload, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	return os.WriteFile(path, payload, 0o600)
}

func LoadBlockedDomainsFromFiles(paths ...string) []string {
	if len(paths) == 0 {
		return nil
	}
	all := make([]string, 0, 128)
	for _, p := range paths {
		all = append(all, loadDomainFile(p)...)
	}
	return normalizeDomains(all)
}

func parseDomainPayload(raw []byte) []string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	if csvDomains := parseDomainsFromCSV(raw); len(csvDomains) > 0 {
		return normalizeDomains(csvDomains)
	}
	var lines []string
	if strings.HasPrefix(trimmed, "[") {
		var arr []string
		if err := json.Unmarshal(raw, &arr); err == nil {
			return normalizeDomains(arr)
		}
	}
	for _, line := range strings.Split(trimmed, "\n") {
		s := extractDomainFromLine(line)
		if s == "" {
			continue
		}
		lines = append(lines, s)
	}
	return normalizeDomains(lines)
}

func parseDomainsFromCSV(raw []byte) []string {
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil || len(records) < 2 {
		return nil
	}
	header := records[0]
	urlIdx := -1
	for i, col := range header {
		if strings.EqualFold(strings.TrimSpace(col), "url") {
			urlIdx = i
			break
		}
	}
	if urlIdx < 0 {
		return nil
	}
	out := make([]string, 0, len(records)-1)
	for _, rec := range records[1:] {
		if urlIdx >= len(rec) {
			continue
		}
		host := hostFromURLLike(rec[urlIdx])
		if host == "" {
			continue
		}
		out = append(out, host)
	}
	return out
}

func extractDomainFromLine(line string) string {
	s := strings.TrimSpace(strings.ToLower(line))
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "#") || strings.HasPrefix(s, ";") || strings.HasPrefix(s, "!") || strings.HasPrefix(s, "//") {
		return ""
	}
	if idx := strings.Index(s, "#"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if strings.HasPrefix(s, "server=/") {
		rest := strings.TrimPrefix(s, "server=/")
		if idx := strings.Index(rest, "/"); idx >= 0 {
			return normalizeRule(rest[:idx])
		}
	}
	if strings.Contains(s, " ") || strings.Contains(s, "\t") {
		parts := strings.Fields(s)
		if len(parts) >= 2 {
			last := parts[len(parts)-1]
			if last != "localhost" && last != "local" {
				return normalizeRule(last)
			}
		}
	}
	if strings.HasPrefix(s, "||") {
		s = strings.TrimPrefix(s, "||")
		if idx := strings.IndexAny(s, "^/$"); idx >= 0 {
			s = s[:idx]
		}
		return normalizeRule(s)
	}
	return normalizeRule(s)
}

func hostFromURLLike(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return normalizeRule(raw)
	}
	return normalizeRule(u.Hostname())
}

func (p *HTTPBlockedListProvider) sourceTemplates(country string) []string {
	overrideMany := strings.TrimSpace(os.Getenv("RESULTPROXY_BLOCKED_LIST_SOURCES"))
	if overrideMany != "" {
		parts := strings.Split(overrideMany, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if strings.TrimSpace(p.ListURLTemplate) != "" {
		return []string{p.ListURLTemplate}
	}
	return defaultPublicSourceTemplates(country)
}

func defaultPublicSourceTemplates(country string) []string {
	cc := strings.ToLower(strings.TrimSpace(country))
	if cc == "" {
		return nil
	}
	if cc == "ru" || cc == "ua" {
		// RU (and UA — including Crimea/Donbas ISPs that resolve as UA in
		// GeoIP while sitting behind RU TSPU) has proper RKN-registry-based
		// blocklists, so we do NOT use the citizenlab test-lists here. Those
		// are censorship-MEASUREMENT probe lists (sites to test, including
		// popular controls) — for RU they inject ~2000 domestic/allowed
		// domains (ok.ru, mail.ru, vk.com, yandex.ru, dzen.ru, even state
		// media like kremlin.ru / tass.ru / ria.ru). As a blocklist that both
		// routed those sites through the proxy and, on Android, matched their
		// apps into the Smart per-app allowlist.
		return []string{
			// Реестровые + «режут RU» списки. Re:filter domains_all ~86k записей,
			// 1.4 MB — в лимит 8 MB LimitReader укладывается с запасом.
			"https://raw.githubusercontent.com/itdoginfo/allow-domains/main/Russia/inside-raw.lst",
			"https://raw.githubusercontent.com/1andrevich/Re-filter-lists/main/domains_all.lst",
			"https://raw.githubusercontent.com/1andrevich/Re-filter-lists/main/community.lst",
			// Точечные сервис-списки: побочные домены Discord/YouTube и сервисы,
			// гео-блокирующие RU (Google AI Studio) — их нет в реестровых списках.
			"https://raw.githubusercontent.com/itdoginfo/allow-domains/main/Services/discord.lst",
			"https://raw.githubusercontent.com/itdoginfo/allow-domains/main/Services/youtube.lst",
			"https://raw.githubusercontent.com/itdoginfo/allow-domains/main/Services/google_ai.lst",
			// Курируемый сообществом Discord-веер + Cloudflare-ECH хвосты.
			"https://raw.githubusercontent.com/Flowseal/zapret-discord-youtube/main/lists/list-general.txt",
		}
	}
	// Other countries have no curated list here — fall back to the citizenlab
	// per-country test-list. Imperfect (it is a probe list, not a blocklist),
	// but the only per-country source available.
	base := "https://raw.githubusercontent.com/citizenlab/test-lists/master/lists/"
	return []string{
		base + "global.csv",
		base + cc + ".csv",
	}
}

// compressDomainSuffixes drops entries already covered by a parent suffix in
// the same list (cdn.discord.com is redundant next to discord.com). Keeps
// input order. Input must be normalized (see normalizeDomains).
//
// Ported from the desktop tree along with the expanded RU source list: with
// ~86k merged domains the redundant children are a meaningful chunk of both
// the cache file and the sing-box config we hand the engine.
func compressDomainSuffixes(domains []string) []string {
	if len(domains) < 2 {
		return domains
	}
	set := make(map[string]struct{}, len(domains))
	for _, d := range domains {
		set[d] = struct{}{}
	}
	out := make([]string, 0, len(domains))
	for _, d := range domains {
		covered := false
		for h := d; ; {
			idx := strings.Index(h, ".")
			if idx < 0 {
				break
			}
			h = h[idx+1:]
			if _, ok := set[h]; ok {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, d)
		}
	}
	return out
}

func (p *HTTPBlockedListProvider) countryEndpoints() []string {
	overrideMany := strings.TrimSpace(os.Getenv("RESULTPROXY_COUNTRY_SOURCES"))
	if overrideMany != "" {
		parts := strings.Split(overrideMany, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	apiURL := strings.TrimSpace(p.CountryURL)
	if apiURL == "" {
		apiURL = DefaultCountryAPIURL
	}
	return []string{apiURL}
}

func (p *HTTPBlockedListProvider) resolveCountryFromEndpoint(ctx context.Context, endpoint string) (string, error) {
	// Enforce HTTPS — no plaintext IP traffic to country detection endpoints.
	if u, err := url.Parse(endpoint); err == nil && u.Scheme != "https" {
		return "", fmt.Errorf("country API must use https, got %q", endpoint)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "ResultV")
	resp, err := p.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("country service http %d: %s", resp.StatusCode, endpoint)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	keys := []string{"country", "country_code", "countryCode", "countryCodeIso2"}
	for _, key := range keys {
		if v, ok := body[key]; ok {
			if s, ok := v.(string); ok {
				cc := strings.ToLower(strings.TrimSpace(s))
				if len(cc) == 2 {
					return cc, nil
				}
			}
		}
	}
	return "", fmt.Errorf("country code not found: %s", endpoint)
}
