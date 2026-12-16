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
	"mime"
	"net"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/publicsuffix"

	"resultproxy-wails/internal/verdict"
)

const (
	webAssetTTL             = 5 * time.Minute
	webAssetRetryCooldown   = 30 * time.Second
	maxWebAssetOrigins      = 256
	maxWebAssetHostsPerPage = 8
	maxWebAssetTargets      = 8
)

type webAssetPaths struct {
	script       string
	secondScript string
	style        string
}

func mediaType(value string) string {
	kind, _, _ := mime.ParseMediaType(value)
	return kind
}

func webProbeHost(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if len(host) > 253 {
		return ""
	}
	for _, c := range host {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return ""
		}
	}
	suffix, icann := publicsuffix.PublicSuffix(host)
	if net.ParseIP(host) != nil || suffix == host || (!icann && !strings.Contains(suffix, ".")) {
		return ""
	}
	return host
}

// Inspect public HTML for external scripts and styles. Query-bearing URLs may
// contain credentials and are not replayed. A hint alone never starts a request
// to the external host. The router must see a real connection to that hostname.
func webAssetsInPage(body []byte, pageHost string) map[string]webAssetPaths {
	assets := make(map[string]webAssetPaths)
	tokens := html.NewTokenizer(bytes.NewReader(body))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return assets
		case html.StartTagToken, html.SelfClosingTagToken:
		default:
			continue
		}
		tag := tokens.Token()
		if tag.Data != "script" && tag.Data != "link" {
			continue
		}
		var src, href, rel string
		for _, attr := range tag.Attr {
			switch attr.Key {
			case "src":
				src = attr.Val
			case "href":
				href = attr.Val
			case "rel":
				rel = strings.ToLower(attr.Val)
			}
		}
		stylesheet := tag.Data == "link" && rel == "stylesheet"
		if tag.Data == "link" && !stylesheet {
			continue
		}
		raw := src
		if stylesheet {
			raw = href
		}
		if len(raw) > 1024 {
			continue
		}
		if strings.HasPrefix(raw, "//") {
			raw = "https:" + raw
		}
		address, err := url.Parse(raw)
		if err != nil || address.Scheme != "https" || address.User != nil ||
			address.Port() != "" || address.RawQuery != "" || address.ForceQuery {
			continue
		}
		host := webProbeHost(address.Hostname())
		if host == "" || host == pageHost {
			continue
		}
		current, found := assets[host]
		if !found && len(assets) >= maxWebAssetHostsPerPage {
			continue
		}
		address.Fragment, address.RawFragment = "", ""
		switch strings.ToLower(path.Ext(address.Path)) {
		case ".js", ".mjs":
			if tag.Data == "script" {
				if current.script == "" {
					current.script = address.String()
				} else if current.secondScript == "" && address.String() != current.script {
					current.secondScript = address.String()
				}
			}
		case ".css":
			if stylesheet && current.style == "" {
				current.style = address.String()
			}
		}
		if current != (webAssetPaths{}) {
			assets[host] = current
		}
	}
}

type webResource struct {
	url string
	css bool
}

func (paths webAssetPaths) resources() []webResource {
	var resources []webResource
	for _, resource := range [...]webResource{{paths.script, false}, {paths.secondScript, false}, {paths.style, true}} {
		if resource.url != "" {
			resources = append(resources, resource)
		}
	}
	return resources
}

// A response proves only the selected URLs and the bytes that were read.
func fetchWebResourceList(ctx context.Context, viaVPN bool, dial probeDialContext, resources []webResource, observe func(probeOutcome)) []probeOutcome {
	out := make([]probeOutcome, len(resources))
	var wg sync.WaitGroup
	wg.Add(len(resources))
	for i, resource := range resources {
		go func(idx int, res webResource) {
			defer wg.Done()
			result := probeFetch(ctx, res.url, viaVPN, dial)
			result.ContentUnusable = result.Status < 200 || result.Status >= 300 ||
				result.Bytes == 0 || !webAssetMediaType(result.ContentType, res.css)
			if observe != nil {
				observe(result)
			}
			out[idx] = result
		}(i, resource)
	}
	wg.Wait()
	return out
}

func classifyWebResources(direct, viaNode []probeOutcome) (decision verdict.Decision, reachable bool) {
	allDirect := len(direct) > 0 && len(direct) == len(viaNode)
	for i := range direct {
		if i >= len(viaNode) {
			allDirect = false
			break
		}
		if direct[i].reachable() || viaNode[i].reachable() {
			reachable = true
		}
		d := classifyProbe(direct[i], viaNode[i])
		if d == verdict.Proxy {
			return verdict.Proxy, true
		}
		if d != verdict.Direct {
			allDirect = false
		}
	}
	if allDirect {
		return verdict.Direct, reachable
	}
	return verdict.Unknown, reachable
}

func allOutcomesUsable(outcomes []probeOutcome) bool {
	if len(outcomes) == 0 {
		return false
	}
	for _, o := range outcomes {
		if !o.usable() {
			return false
		}
	}
	return true
}

func anyOutcomeUsable(outcomes []probeOutcome) bool {
	for _, o := range outcomes {
		if o.usable() {
			return true
		}
	}
	return false
}

func anyOutcomeFailsDirect(outcomes []probeOutcome) bool {
	for _, o := range outcomes {
		if o.failsDirect() || o.ContentUnusable {
			return true
		}
	}
	return false
}

func webAssetMediaType(contentType string, css bool) bool {
	kind := mediaType(contentType)
	if css {
		return kind == "text/css"
	}
	switch kind {
	case "application/javascript", "text/javascript", "application/x-javascript", "application/ecmascript", "text/ecmascript":
		return true
	default:
		return false
	}
}

type webAsset struct {
	paths    webAssetPaths
	expires  time.Time
	scope    context.Context
	mu       sync.Mutex
	started  bool
	ready    chan struct{}
	done     chan struct{}
	route    verdict.Decision
	final    verdict.Decision
	fallback atomic.Uint32
	vpnWorks atomic.Bool
	targets  map[string]*webAsset
}

func (a *webAsset) forTarget(key string) *webAsset {
	if key == "" {
		return a
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.targets == nil {
		a.targets = make(map[string]*webAsset)
	}
	if route := a.targets[key]; route != nil {
		return route
	}
	if len(a.targets) >= maxWebAssetTargets {
		for k := range a.targets {
			delete(a.targets, k)
			break
		}
	}
	route := &webAsset{paths: a.paths, expires: a.expires, scope: a.scope, ready: make(chan struct{}), done: make(chan struct{})}
	a.targets[key] = route
	return route
}

func withProbeScope(parent, scope context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	if scope == nil {
		return ctx, cancel
	}
	stop := context.AfterFunc(scope, cancel)
	if scope.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
}

func (a *webAsset) selectRoute(ctx, session context.Context, host string, gate *probeGate, dialDirect, dialVPN probeDialContext) smartChoice {
	if a == nil || ctx.Err() != nil || gate == nil || a.scope != nil && a.scope.Err() != nil {
		return chooseRace
	}
	for {
		a.mu.Lock()
		if a.started {
			a.mu.Unlock()
			break
		}
		resources := a.paths.resources()
		key := "assets:" + host
		release, retry := gate.tryAcquire(key, len(resources)*2, probeInteractive, a.scope)
		if release == nil {
			a.mu.Unlock()
			if _, bounded := ctx.Deadline(); retry == nil || !bounded {
				return chooseRace
			}
			select {
			case <-retry:
				continue
			case <-ctx.Done():
				return chooseRace
			}
		}
		a.started = true
		a.mu.Unlock()
		go func() {
			defer release()
			ctx, cancel := withProbeScope(session, a.scope)
			defer cancel()
			probeCtx, stopProbe := context.WithTimeout(ctx, probeRecheckTimeout)
			defer stopProbe()
			var published bool
			publishRoute := func(route verdict.Decision) {
				if !published {
					published = true
					a.route = route
					close(a.ready)
				}
			}

			type sideResult struct {
				viaVPN   bool
				outcomes []probeOutcome
			}
			sides := make(chan sideResult, 2)
			go func() {
				sides <- sideResult{false, fetchWebResourceList(probeCtx, false, dialDirect, resources, nil)}
			}()
			go func() {
				sides <- sideResult{true, fetchWebResourceList(probeCtx, true, dialVPN, resources, func(outcome probeOutcome) {
					if outcome.usable() {
						a.vpnWorks.Store(true)
					}
				})}
			}()

			var directOut, vpnOut []probeOutcome
			var directDone, vpnDone bool
			grace := time.NewTimer(probeDirectGrace)
			defer grace.Stop()
			graceC := grace.C
			var graceExpired bool
			for received := 0; received < 2; {
				select {
				case r := <-sides:
					received++
					if r.viaVPN {
						vpnOut, vpnDone = r.outcomes, true
					} else {
						directOut, directDone = r.outcomes, true
					}
					if ctx.Err() != nil {
						continue
					}
					switch {
					case !r.viaVPN && allOutcomesUsable(directOut):
						a.fallback.Store(uint32(verdict.Direct))
						publishRoute(verdict.Direct)
					case vpnDone && anyOutcomeUsable(vpnOut) && (len(directOut) == 0 || anyOutcomeFailsDirect(directOut)):
						a.fallback.Store(uint32(verdict.Proxy))
					case !vpnDone && anyOutcomeFailsDirect(directOut):
						a.fallback.Store(uint32(verdict.Proxy))
					case vpnDone && anyOutcomeUsable(vpnOut):
						a.fallback.Store(uint32(verdict.Proxy))
					}
					if graceExpired && vpnDone && anyOutcomeUsable(vpnOut) && !directDone {
						publishRoute(verdict.Proxy)
					}
				case <-graceC:
					graceExpired = true
					graceC = nil
					if ctx.Err() == nil && vpnDone && anyOutcomeUsable(vpnOut) && !directDone {
						publishRoute(verdict.Proxy)
					}
				}
			}
			if ctx.Err() == nil {
				decision, reachable := classifyWebResources(directOut, vpnOut)
				a.final = decision
				gate.recordInScope(key, reachable, a.scope)
			} else {
				a.final = verdict.Unknown
			}
			close(a.done)
			publishRoute(a.final)
		}()
		break
	}
	select {
	case <-a.ready:
		return a.currentRoute()
	case <-ctx.Done():
		if a.scope != nil && a.scope.Err() != nil {
			return chooseRace
		}
		select {
		case <-a.ready:
			return a.currentRoute()
		default:
			if a.vpnWorks.Load() {
				return chooseProxy
			}
			return choiceFor(verdict.Decision(a.fallback.Load()))
		}
	}
}

func (a *webAsset) currentRoute() smartChoice {
	if a == nil || a.scope != nil && a.scope.Err() != nil {
		return chooseRace
	}
	select {
	case <-a.done:
		return choiceFor(a.final)
	default:
	}
	select {
	case <-a.ready:
		return choiceFor(a.route)
	default:
		return chooseRace
	}
}

type smartWebAssets struct {
	ctx   context.Context
	gate  *probeGate
	store *verdict.Store

	mu      sync.Mutex
	scope   context.Context
	scanned map[string]time.Time
	hints   map[string]*webAsset
	pending int
	changed chan struct{}
}

func newSmartWebAssets(ctx context.Context, store *verdict.Store) *smartWebAssets {
	return &smartWebAssets{
		ctx:     ctx,
		gate:    newProbeGate(nil),
		store:   store,
		scanned: make(map[string]time.Time),
		hints:   make(map[string]*webAsset),
		changed: make(chan struct{}),
	}
}

func (a *smartWebAssets) refreshScopeLocked() {
	if a.store == nil {
		return
	}
	scope := a.store.ProbeScope()
	if scope != a.scope {
		a.scope = scope
		clear(a.scanned)
		clear(a.hints)
		a.pending = 0
		close(a.changed)
		a.changed = make(chan struct{})
	}
}

func (a *smartWebAssets) discover(host string, viaVPN bool, dial probeDialContext, priority probePriority) {
	host = webProbeHost(host)
	if host == "" {
		return
	}
	a.mu.Lock()
	a.refreshScopeLocked()
	now := time.Now()
	if now.Before(a.scanned[host]) || a.hintLocked(host, now) != nil {
		a.mu.Unlock()
		return
	}
	if len(a.scanned) >= maxWebAssetOrigins {
		for origin, expiry := range a.scanned {
			if !now.Before(expiry) {
				delete(a.scanned, origin)
			}
		}
		for name, hint := range a.hints {
			if !now.Before(hint.expires) {
				delete(a.hints, name)
			}
		}
	}
	if len(a.scanned) >= maxWebAssetOrigins {
		a.mu.Unlock()
		return
	}
	releaseBudget, admitted := a.gate.acquire("page:"+host, 1, priority, a.scope)
	if !admitted {
		a.mu.Unlock()
		return
	}
	a.scanned[host] = now.Add(webAssetTTL)
	a.pending++
	scope := a.scope
	a.mu.Unlock()

	go func() {
		defer releaseBudget()
		parent, release := withProbeScope(a.ctx, scope)
		defer release()
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		defer cancel()
		page := fetchHTTPSProbe(ctx, "https://"+host+"/", viaVPN, dial, true)

		a.mu.Lock()
		defer a.mu.Unlock()
		a.refreshScopeLocked()
		if scope != a.scope {
			return
		}
		now := time.Now()
		if page.Err != nil || !page.reachable() {
			a.scanned[host] = now.Add(webAssetRetryCooldown)
		}
		for name, paths := range page.Assets {
			if a.hintLocked(name, now) == nil {
				a.hints[name] = &webAsset{paths: paths, expires: now.Add(webAssetTTL), scope: scope, ready: make(chan struct{}), done: make(chan struct{})}
			}
		}
		a.pending--
		close(a.changed)
		a.changed = make(chan struct{})
	}()
}

func (a *smartWebAssets) hintLocked(host string, now time.Time) *webAsset {
	hint := a.hints[host]
	if hint != nil && now.Before(hint.expires) {
		return hint
	}
	return nil
}

func (a *smartWebAssets) lookup(host string) *webAsset {
	host = webProbeHost(host)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refreshScopeLocked()
	return a.hintLocked(host, time.Now())
}

func (a *smartWebAssets) hasPending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refreshScopeLocked()
	return a.pending > 0
}

func (a *smartWebAssets) wait(ctx context.Context, host string) *webAsset {
	host = webProbeHost(host)
	if host == "" {
		return nil
	}
	for {
		a.mu.Lock()
		a.refreshScopeLocked()
		hint, pending, changed := a.hintLocked(host, time.Now()), a.pending, a.changed
		a.mu.Unlock()
		if hint != nil || pending == 0 {
			return hint
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
	}
}
