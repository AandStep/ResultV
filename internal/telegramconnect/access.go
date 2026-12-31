package telegramconnect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	AccessPath          = Prefix + "/access/"
	AccessLifetime      = 10 * time.Minute
	ExpiredAccessWindow = 7 * 24 * time.Hour
	AccessTitle         = "Временный доступ к Telegram"
	AccessName          = AccessTitle

	accessTag          = "RV_TG_ACCESS"
	accessUserPrefix   = "rv_tg_"
	accessTrafficLimit = 100 << 20
	accessPerMinute    = 20
	accessMaxLeases    = 500
	ownerCacheTTL      = time.Hour
	ownerCacheMax      = 2048
	maxDescriptionLen  = 240
	maxUALen           = 64
)

var accessUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// AccessConfig describes the Telegram-only inbound and the squad that grants it.
type AccessConfig struct {
	RemnawaveURL string
	Token        string
	Squad        string
	Address      string
	Port         int
	ServerName   string
	XHTTPPath    string
	PublicKey    string
	ShortID      string
	Logf         func(format string, args ...any)
}

func (c AccessConfig) complete() bool {
	validTransport := c.PublicKey != "" && c.ShortID != ""
	if c.XHTTPPath != "" {
		validTransport = strings.HasPrefix(c.XHTTPPath, "/") && !strings.ContainsAny(c.XHTTPPath, "?#\r\n ")
	}
	return c.RemnawaveURL != "" && c.Token != "" && accessUUID.MatchString(c.Squad) &&
		c.Address != "" && c.Port > 0 && c.Port < 65536 && c.ServerName != "" &&
		validTransport
}

type accessOrigin struct {
	Source    string
	ShortUUID string
	UserAgent string
	ClientIP  string
}

type accessOwner struct {
	ID         int64
	Username   string
	TelegramID int64
}

func (o accessOwner) summary() string {
	var parts []string
	if o.ID > 0 {
		parts = append(parts, "id="+strconv.FormatInt(o.ID, 10))
	}
	if o.TelegramID > 0 {
		parts = append(parts, "tg="+strconv.FormatInt(o.TelegramID, 10))
	}
	if u := sanitizeText(o.Username, 64); u != "" {
		parts = append(parts, "user="+u)
	}
	return strings.Join(parts, " ")
}

type cachedOwner struct {
	owner   accessOwner
	found   bool
	expires time.Time
}

type accessLease struct {
	id           int64
	username     string
	uuid         string
	expires      time.Time
	ownerSummary string
}

type AccessIssuer struct {
	cfg    AccessConfig
	client *http.Client
	now    func() time.Time

	mu     sync.Mutex
	leases map[string]accessLease
	owners map[string]cachedOwner
	recent []time.Time
}

// NewAccessIssuer returns nil when the configuration is incomplete, which
// disables temporary access everywhere it is offered.
func NewAccessIssuer(cfg AccessConfig) *AccessIssuer {
	if !cfg.complete() {
		return nil
	}
	cfg.RemnawaveURL = strings.TrimRight(cfg.RemnawaveURL, "/")
	return &AccessIssuer{
		cfg:    cfg,
		now:    time.Now,
		leases: make(map[string]accessLease),
		owners: make(map[string]cachedOwner),
		client: &http.Client{
			Timeout:       8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (b *AccessIssuer) logf(format string, args ...any) {
	if b != nil && b.cfg.Logf != nil {
		b.cfg.Logf(format, args...)
	}
}

func (b *AccessIssuer) issue(ctx context.Context, key string, origins ...accessOrigin) (accessLease, error) {
	var origin accessOrigin
	if len(origins) > 0 {
		origin = origins[0]
	}
	ua := sanitizeText(origin.UserAgent, maxUALen)
	ip := sanitizeIP(origin.ClientIP)
	src := origin.Source
	if src == "" {
		src = "unknown"
	}

	b.mu.Lock()
	now := b.now()
	for k, lease := range b.leases {
		if !lease.expires.After(now) {
			delete(b.leases, k)
		}
	}
	if lease, ok := b.leases[key]; ok {
		b.mu.Unlock()
		b.logf("access reused: temp_id=%d temp_user=%s source=%s owner=%q ua=%q ip=%s",
			lease.id, lease.username, src, lease.ownerSummary, ua, ip)
		return lease, nil
	}
	owner, needLookup := b.cachedOwnerLocked(origin.ShortUUID, now)
	b.mu.Unlock()

	if needLookup && origin.Source == "expired_sub" && origin.ShortUUID != "" {
		if lookedUp, ok, cacheable := b.lookupOwner(ctx, origin.ShortUUID); cacheable {
			b.mu.Lock()
			b.storeOwnerLocked(origin.ShortUUID, lookedUp, ok, b.now())
			b.mu.Unlock()
			if ok {
				owner = lookedUp
			}
		}
	}

	ownerSummary := owner.summary()
	description := formatAccessDescription(origin.Source, ownerSummary, ua, ip)

	b.mu.Lock()
	defer b.mu.Unlock()
	now = b.now()
	for k, lease := range b.leases {
		if !lease.expires.After(now) {
			delete(b.leases, k)
		}
	}
	if lease, ok := b.leases[key]; ok {
		b.logf("access reused: temp_id=%d temp_user=%s source=%s owner=%q ua=%q ip=%s",
			lease.id, lease.username, src, lease.ownerSummary, ua, ip)
		return lease, nil
	}
	for len(b.recent) > 0 && now.Sub(b.recent[0]) >= time.Minute {
		b.recent = b.recent[1:]
	}
	if len(b.recent) >= accessPerMinute || len(b.leases) >= accessMaxLeases {
		b.logf("access denied: reason=rate_limit source=%s owner=%q ua=%q ip=%s",
			src, ownerSummary, ua, ip)
		return accessLease{}, ErrUnavailable
	}
	b.recent = append(b.recent, now)

	tempUsername := accessUserPrefix + newCode()[:24]
	expires := now.Add(AccessLifetime)
	body, _ := json.Marshal(map[string]any{
		"username":             tempUsername,
		"expireAt":             expires.UTC().Format(time.RFC3339),
		"activeInternalSquads": []string{b.cfg.Squad},
		"trafficLimitBytes":    accessTrafficLimit,
		"trafficLimitStrategy": "NO_RESET",
		"tag":                  accessTag,
		"description":          description,
	})
	var created struct {
		Response struct {
			ID        int64  `json:"id"`
			VLESSUUID string `json:"vlessUuid"`
		} `json:"response"`
	}
	status, err := b.call(ctx, http.MethodPost, "/api/users", body, &created)
	if err != nil || (status != http.StatusOK && status != http.StatusCreated) ||
		!accessUUID.MatchString(created.Response.VLESSUUID) {
		b.logf("access denied: reason=panel_error status=%d source=%s owner=%q ua=%q ip=%s",
			status, src, ownerSummary, ua, ip)
		return accessLease{}, ErrUnavailable
	}
	lease := accessLease{
		id:           created.Response.ID,
		username:     tempUsername,
		uuid:         created.Response.VLESSUUID,
		expires:      expires,
		ownerSummary: ownerSummary,
	}
	b.leases[key] = lease
	b.logf("access issued: temp_id=%d temp_user=%s source=%s owner=%q ua=%q ip=%s",
		lease.id, lease.username, src, ownerSummary, ua, ip)
	return lease, nil
}

func (b *AccessIssuer) cachedOwnerLocked(shortUUID string, now time.Time) (accessOwner, bool) {
	if shortUUID == "" {
		return accessOwner{}, false
	}
	entry, ok := b.owners[shortUUID]
	if !ok || !entry.expires.After(now) {
		delete(b.owners, shortUUID)
		return accessOwner{}, true
	}
	if !entry.found {
		return accessOwner{}, false
	}
	return entry.owner, false
}

func (b *AccessIssuer) storeOwnerLocked(shortUUID string, owner accessOwner, found bool, now time.Time) {
	if shortUUID == "" {
		return
	}
	if len(b.owners) >= ownerCacheMax {
		for k, entry := range b.owners {
			if !entry.expires.After(now) {
				delete(b.owners, k)
			}
		}
		if len(b.owners) >= ownerCacheMax {
			b.owners = make(map[string]cachedOwner)
		}
	}
	b.owners[shortUUID] = cachedOwner{
		owner:   owner,
		found:   found,
		expires: now.Add(ownerCacheTTL),
	}
}

func (b *AccessIssuer) lookupOwner(ctx context.Context, shortUUID string) (accessOwner, bool, bool) {
	filterJSON, err := json.Marshal([]map[string]string{{"id": "shortUuid", "value": shortUUID}})
	if err != nil {
		return accessOwner{}, false, false
	}
	query := url.Values{
		"start":       {"0"},
		"size":        {"1"},
		"filters":     {string(filterJSON)},
		"filterModes": {`{"shortUuid":"equals"}`},
	}
	var list struct {
		Response struct {
			Users []struct {
				ID         int64  `json:"id"`
				Username   string `json:"username"`
				TelegramID int64  `json:"telegramId"`
				ShortUUID  string `json:"shortUuid"`
			} `json:"users"`
		} `json:"response"`
	}
	status, err := b.call(ctx, http.MethodGet, "/api/users?"+query.Encode(), nil, &list)
	if err != nil || status != http.StatusOK {
		return accessOwner{}, false, false
	}
	for _, user := range list.Response.Users {
		if user.ShortUUID == shortUUID {
			return accessOwner{
				ID:         user.ID,
				Username:   user.Username,
				TelegramID: user.TelegramID,
			}, true, true
		}
	}
	return accessOwner{}, false, true
}

func formatAccessDescription(source, ownerSummary, ua, ip string) string {
	var parts []string
	switch source {
	case "expired_sub":
		parts = append(parts, "Expired sub")
	case "desktop_login":
		parts = append(parts, "Desktop login")
	default:
		parts = append(parts, "Temporary Telegram access")
	}
	if ownerSummary != "" {
		parts = append(parts, ownerSummary)
	}
	if ua != "" {
		parts = append(parts, ua)
	}
	if ip != "" {
		parts = append(parts, ip)
	}
	return truncateRunes(strings.Join(parts, " | "), maxDescriptionLen)
}

func requestClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if ip := sanitizeIP(first); ip != "" {
			return ip
		}
	}
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		if ip := sanitizeIP(xri); ip != "" {
			return ip
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if ip := sanitizeIP(host); ip != "" {
			return ip
		}
	}
	return sanitizeIP(r.RemoteAddr)
}

func sanitizeIP(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if ip := net.ParseIP(trimmed); ip != nil {
		return ip.String()
	}
	return ""
}

func sanitizeText(raw string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return truncateRunes(cleaned, maxRunes)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

func (b *AccessIssuer) call(ctx context.Context, method, path string, body []byte, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, b.cfg.RemnawaveURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+b.cfg.Token)
	resp, err := b.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode < 300 {
		if err := decodeJSON(resp.Body, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

// Sweep deletes temporary users whose lease is over. Only users carrying both
// the access tag and the generated name prefix are ever touched.
func (b *AccessIssuer) Sweep(ctx context.Context) error {
	query := url.Values{
		"start": {"0"}, "size": {"200"},
		"filters":     {`[{"id":"tag","value":"` + accessTag + `"}]`},
		"filterModes": {`{"tag":"equals"}`},
	}
	var list struct {
		Response struct {
			Users []struct {
				ID       int64     `json:"id"`
				Username string    `json:"username"`
				Tag      string    `json:"tag"`
				ExpireAt time.Time `json:"expireAt"`
			} `json:"users"`
		} `json:"response"`
	}
	status, err := b.call(ctx, http.MethodGet, "/api/users?"+query.Encode(), nil, &list)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("listing temporary users: HTTP %d", status)
	}
	now := b.now()
	var failed error
	for _, user := range list.Response.Users {
		if user.Tag != accessTag || !strings.HasPrefix(user.Username, accessUserPrefix) ||
			user.ID <= 0 || user.ExpireAt.After(now) {
			continue
		}
		status, err := b.call(ctx, http.MethodDelete, "/api/users/"+strconv.FormatInt(user.ID, 10), nil, nil)
		if err != nil || (status != http.StatusOK && status != http.StatusNoContent) {
			failed = errors.Join(failed, fmt.Errorf("deleting temporary user %d: HTTP %d %v", user.ID, status, err))
		}
	}
	return failed
}

// RunSweeper removes expired temporary users once a minute until ctx ends.
func (b *AccessIssuer) RunSweeper(ctx context.Context, report func(error)) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := b.Sweep(ctx); err != nil && report != nil {
			report(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (b *AccessIssuer) name() string {
	if b.cfg.XHTTPPath != "" {
		return "🇳🇱 " + AccessTitle + " | Каскад"
	}
	return AccessName
}

func (b *AccessIssuer) link(lease accessLease) string {
	query := url.Values{
		"encryption": {"none"}, "fp": {"chrome"}, "sni": {b.cfg.ServerName},
	}
	if b.cfg.XHTTPPath != "" {
		query.Set("type", "xhttp")
		query.Set("security", "tls")
		query.Set("mode", "auto")
		query.Set("path", b.cfg.XHTTPPath)
	} else {
		query.Set("type", "tcp")
		query.Set("security", "reality")
		query.Set("flow", "xtls-rprx-vision")
		query.Set("pbk", b.cfg.PublicKey)
		query.Set("sid", b.cfg.ShortID)
	}
	u := url.URL{
		Scheme: "vless", User: url.User(lease.uuid),
		Host:     net.JoinHostPort(b.cfg.Address, strconv.Itoa(b.cfg.Port)),
		RawQuery: query.Encode(), Fragment: b.name(),
	}
	return u.String()
}

func (b *AccessIssuer) outbound(lease accessLease) map[string]any {
	user := map[string]any{"id": lease.uuid, "encryption": "none"}
	var stream map[string]any
	if b.cfg.XHTTPPath != "" {
		stream = map[string]any{
			"network": "xhttp", "security": "tls",
			"tlsSettings":   map[string]any{"serverName": b.cfg.ServerName, "fingerprint": "chrome"},
			"xhttpSettings": map[string]any{"mode": "auto", "path": b.cfg.XHTTPPath},
		}
	} else {
		user["flow"] = "xtls-rprx-vision"
		stream = map[string]any{
			"network": "tcp", "tcpSettings": map[string]any{}, "security": "reality",
			"realitySettings": map[string]any{
				"serverName": b.cfg.ServerName, "publicKey": b.cfg.PublicKey,
				"shortId": b.cfg.ShortID, "fingerprint": "chrome",
			},
		}
	}
	return map[string]any{
		"tag":      "proxy",
		"protocol": "vless",
		"settings": map[string]any{"vnext": []any{map[string]any{
			"address": b.cfg.Address,
			"port":    b.cfg.Port,
			"users":   []any{user},
		}}},
		"streamSettings": stream,
	}
}

func (b *AccessIssuer) userinfo(lease accessLease) string {
	return fmt.Sprintf("upload=0; download=0; total=%d; expire=%d", accessTrafficLimit, lease.expires.Unix())
}

// IsAccessSubscription reports whether raw points at a temporary Telegram access list.
func IsAccessSubscription(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "result-service.ru") &&
		u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
		strings.HasPrefix(u.EscapedPath(), AccessPath) && validCode(strings.TrimPrefix(u.EscapedPath(), AccessPath))
}
