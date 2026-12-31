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

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/logger"
	"resultproxy-wails/internal/proxy"
	"resultproxy-wails/internal/system"
	"resultproxy-wails/internal/telegramconnect"
	"resultproxy-wails/internal/updater"
)

var stableHWIDProvider = config.StableHardwareID

// sameHostReferer returns referer when its host matches imageURL's host
// (case-insensitive), else "". Stops the subscription URL (often containing
// an opaque access token in the path) from leaking to third-party icon hosts.
func sameHostReferer(referer, imageURL string) string {
	if strings.TrimSpace(referer) == "" {
		return ""
	}
	ru, err := url.Parse(referer)
	if err != nil || ru.Host == "" {
		return ""
	}
	iu, err := url.Parse(imageURL)
	if err != nil || iu.Host == "" {
		return ""
	}
	if !strings.EqualFold(ru.Host, iu.Host) {
		return ""
	}
	return referer
}

const subscriptionPageUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36"

type subscriptionRequestMetadata struct {
	UserAgent string
	Platform  string
	OSVersion string
	Model     string
	SendHWID  bool
}

type App struct {
	stopControlCenter func()

	ctx    context.Context
	cancel context.CancelFunc

	log          *logger.Logger
	crypto       *config.CryptoService
	config       *config.Manager
	startupReady chan struct{}
	// configNotice is what the UI must tell the user about the stored config
	// after this start: "restored", "reset" or "unavailable".
	configNotice atomic.Pointer[string]
	proxy        *proxy.Manager
	tray         *system.Tray
	killSwitch   system.KillSwitch
	netmon       *system.NetMonitor

	trayIcon []byte

	stateMu       sync.Mutex
	quitRequested bool
	socks5ExitMu  sync.Mutex

	socks5StatusMu sync.Mutex
	socks5Status   socks5ExitStatus

	trayHidden    atomic.Uint32
	noTray        atomic.Bool
	taskbarUnhook func()
	smartProvider *proxy.HTTPBlockedListProvider

	// lastAutoNodeKey is the AutoNodeKey of the AUTO member currently in use.
	// Passed as previousKey to RankAutoCandidates so the active node is always
	// re-measured on equal footing instead of flapping in and out of the
	// shortlist. Empty until a connection is made.
	//
	// lastAutoNodeKeyMu guards it: every tray click dispatches on its own
	// goroutine (system/tray.go's `go t.safeCall(...)`), so a click reading it
	// via ResolveAutoCandidates can run concurrently with another click's
	// connectFromTray writing it. Use getLastAutoNodeKey/setLastAutoNodeKey,
	// never the field directly.
	lastAutoNodeKeyMu sync.RWMutex
	lastAutoNodeKey   string

	// Ranked candidates from the last ResolveAutoCandidates call, per AUTO head
	// ID. ReportAutoConnectOutcome needs the full member entry to rebuild the
	// same AutoNodeKey the probe used; the UI only knows the address.
	autoCandidatesMu sync.Mutex
	autoCandidates   map[string][]config.ProxyEntry
	// resolvingConnect counts active ResolveAutoCandidates calls so background
	// warmups yield and never contend with a live connect on pingEngineSem.
	resolvingConnect atomic.Int32

	// Per-entry relay failover ping cache (dual-relay cascade servers that do
	// not use AUTO groups).
	relayCacheMu      sync.Mutex
	relayCache        map[string]relayPairCacheEntry
	relayPingOverride func(ep config.ProxyEntry, opts proxy.PingOptions) proxy.PingResultDTO

	// How many consecutive mid-session evaluations have agreed that a rival
	// beats the node in use (see autoRecheckOnce). No mutex: the only writer
	// and reader is runAutoRecheckLoop's single goroutine, ticking every
	// autoRecheckInterval.
	autoRecheckStreak int

	startInTray bool

	// What the previous instance was doing when it restarted elevated: the
	// server to connect to and the mode to switch to. Consumed once.
	resumeMu      sync.Mutex
	resumeProxyID string
	resumeMode    string

	deepLinkMu             sync.Mutex
	pendingDeepLink        string
	telegramConnectMu      sync.Mutex
	telegramConnectCancel  context.CancelFunc
	telegramImportChoices  map[string]telegramconnect.AccountSubscription
	telegramImporting      bool
	telegramImportedUsable bool

	updateMu     sync.Mutex
	updateCancel context.CancelFunc

	routingCompileMu  sync.Mutex
	routingCompileGen map[string]uint64
	routingCompileWG  sync.WaitGroup

	// dataDirOverride, when non-empty, replaces getUserDataPath() as the
	// routing-list cache directory. Production leaves it empty (so caches land
	// in system.UserDataDir(), exactly where the engine's buildRoute stats
	// them); tests set it to a temp dir. See routingListDataDir.
	dataDirOverride string

	// leftoverReport holds what startup recovery cleaned up after a prior
	// unclean exit, consumed once by the frontend to show an informational
	// notice. Guarded by leftoverMu.
	leftoverMu     sync.Mutex
	leftoverReport LeftoverReport

	// leftoverDone is closed by recoverLeftovers when startup leftover cleanup
	// finishes (DNS override reverted etc.). The background Smart-list refresh
	// waits on it (bounded) so it only hits the network AFTER a post-crash stale
	// DNS override is gone — otherwise the remote fetch times out and the user
	// silently falls back to direct routing. nil until startup wires it.
	leftoverDone chan struct{}
}

func NewApp() *App {
	return &App{
		log:            logger.New(),
		startupReady:   make(chan struct{}),
		autoCandidates: map[string][]config.ProxyEntry{},
	}
}

func (a *App) SetTrayIcon(icon []byte) {
	a.trayIcon = icon
}

func (a *App) SetStartInTray(v bool) {
	a.startInTray = v
}

// SetResumeAfterElevation is called from main() with what the previous
// instance passed on its elevated relaunch.
func (a *App) SetResumeAfterElevation(proxyID, mode string) {
	a.resumeMu.Lock()
	a.resumeProxyID = proxyID
	a.resumeMode = mode
	a.resumeMu.Unlock()
}

// applyResumeMode saves the mode the previous instance failed to switch to for
// lack of rights, before the frontend reads the config.
func (a *App) applyResumeMode() {
	a.resumeMu.Lock()
	mode := a.resumeMode
	a.resumeMode = ""
	a.resumeMu.Unlock()
	if mode == "" || a.config == nil {
		return
	}
	cfg := a.config.GetConfig()
	if cfg.Settings.Mode == mode {
		return
	}
	cfg.Settings.Mode = mode
	if err := a.config.SaveConfig(cfg); err != nil {
		a.log.Warning(fmt.Sprintf("[CONFIG] Не удалось сохранить режим после перезапуска с правами: %v", err))
		return
	}
	a.log.Info(fmt.Sprintf("[CONFIG] Режим %s применён после перезапуска с правами администратора", mode))
}

// TakePendingConnect hands the frontend the server to connect to on startup
// (elevated relaunch or "connect on startup"), once. It waits for startup leftover recovery first: the
// connect must not race the cleanup of a previous session's TUN and DNS.
func (a *App) TakePendingConnect() string {
	a.resumeMu.Lock()
	id := a.resumeProxyID
	a.resumeProxyID = ""
	a.resumeMu.Unlock()
	if id == "" {
		return ""
	}
	a.waitForLeftoverCleanup(15 * time.Second)
	a.waitForOnline(startupOnlineWait)
	a.log.Info("[СИСТЕМА] Подключение при запуске: подключаемся к выбранному серверу")
	return id
}

// HasPendingConnect reports, without waiting and without taking it, whether
// TakePendingConnect has a server to hand out. The frontend shows the start-up
// connect from the first frame, so the button is never idle under a connect
// that is about to begin.
func (a *App) HasPendingConnect() bool {
	a.resumeMu.Lock()
	defer a.resumeMu.Unlock()
	return a.resumeProxyID != ""
}

func (a *App) GetVersion() string {
	return productVersionFromWailsJSON()
}

func (a *App) subscriptionRequestMetadata() subscriptionRequestMetadata {
	settings := config.DefaultConfig().Settings
	if a.config != nil {
		settings = a.config.GetConfig().Settings
	}
	info := system.SubscriptionDeviceInfo()
	userAgent := strings.TrimSpace(settings.SubscriptionUserAgent)
	if userAgent == "" {
		platform := strings.TrimSpace(info.Platform)
		if platform == "" {
			platform = runtime.GOOS
		}
		uaPlatform := platform
		if strings.EqualFold(platform, "windows") {
			uaPlatform = "Windows"
		}
		uaVersion := strings.TrimSpace(info.OSVersion)
		if uaVersion == "" {
			uaVersion = runtime.GOOS + "_" + runtime.GOARCH
		}
		userAgent = fmt.Sprintf("ResultV/%s/%s/%s", productVersionFromWailsJSON(), uaPlatform, sanitizeUserAgentSegment(uaVersion))
	}
	return subscriptionRequestMetadata{
		UserAgent: userAgent,
		Platform:  firstNonEmpty(strings.TrimSpace(info.Platform), runtime.GOOS),
		OSVersion: firstNonEmpty(strings.TrimSpace(info.OSVersion), runtime.GOOS+"_"+runtime.GOARCH),
		Model:     firstNonEmpty(strings.TrimSpace(info.Model), runtime.GOOS+"_"+runtime.GOARCH),
		SendHWID:  settings.EffectiveSubscriptionSendHWID(),
	}
}

func sanitizeUserAgentSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	replacer := strings.NewReplacer(" ", "_", "\t", "_", "\n", "_", "\r", "_", "/", "_")
	return replacer.Replace(s)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// newUpdater routes update traffic through the live session when there is
// one: GitHub is throttled for many users, and the app's own traffic is
// otherwise kept out of the tunnel.
func (a *App) newUpdater() *updater.Updater {
	u := updater.New()
	if a != nil && a.proxy != nil {
		u.ProxyAddr = a.proxy.UpdateProxyAddr()
	}
	return u
}

// GetUpdateManifest fetches update.json via the Go backend.
// This avoids WebView fetch/CORS/network-policy issues on some Windows setups.
func (a *App) GetUpdateManifest() (*updater.Manifest, error) {
	u := a.newUpdater()
	base := context.Background()
	if a != nil && a.ctx != nil {
		base = a.ctx
	}
	ctx, cancel := context.WithTimeout(base, 20*time.Second)
	defer cancel()
	return u.Check(ctx)
}

// DebugFrontendLog writes a frontend diagnostic line into the shared app log.
// It is intentionally lightweight and best-effort: failures should never
// affect user flows.
func (a *App) DebugFrontendLog(message string) {
	if a == nil || a.log == nil {
		return
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		return
	}
	a.log.Info("[FRONTEND] " + msg)
}

// QueueDeepLink stores a resultv:// URL to be processed once startup finishes.
// Called from main() before Wails has booted.
func (a *App) QueueDeepLink(url string) {
	if !proxy.IsDeepLink(url) {
		return
	}
	a.deepLinkMu.Lock()
	a.pendingDeepLink = url
	a.deepLinkMu.Unlock()
}

// DecodeDeepLink unwraps a resultv:// URL into its underlying subscription
// payload (an http(s) URL, RVSUB1 body, or proxy URI list). Frontend uses this
// for paste flows so the rest of the import path is identical to the
// browser-click flow, which receives the already-decoded payload via the
// "deeplink:received" event.
func (a *App) DecodeDeepLink(url string) (string, error) {
	return proxy.DecodeDeepLink(url)
}

// TakePendingDeepLink hands the frontend the queued resultv:// link and clears
// the queue. This is the ONLY way a link reaches the UI: every arrival — argv
// at cold start, a second instance while we run — is queued here, and the
// "deeplink:received" event is just a nudge telling the frontend to come and
// take it. An event carrying the payload was lost whenever the frontend was
// not listening yet (cold start), and there is no way for Go to know that it
// is; a queue plus a drain has no such window. Draining is atomic, so an
// arrival racing a mount is imported once, not twice.
//
// Returns an empty payload when nothing is queued.
func (a *App) TakePendingDeepLink() map[string]string {
	empty := map[string]string{"payload": "", "source": "", "kind": ""}
	if a == nil {
		return empty
	}
	a.deepLinkMu.Lock()
	url := a.pendingDeepLink
	a.pendingDeepLink = ""
	a.deepLinkMu.Unlock()
	if url == "" {
		return empty
	}
	// A routing link carries a public profile, not an encrypted subscription
	// body: sending it through DecodeDeepLink would only fail to decrypt it.
	// The link itself goes to the UI, which previews it before importing.
	if proxy.DeepLinkKind(url) == proxy.DeepLinkKindRouting {
		a.log.Info("[ССЫЛКА] интерфейс забрал ссылку маршрутизации из очереди")
		return map[string]string{"payload": url, "source": "", "kind": proxy.DeepLinkKindRouting}
	}
	payload, err := proxy.DecodeDeepLink(url)
	if err != nil {
		a.log.Error(fmt.Sprintf("Не удалось обработать ссылку resultv://: %v", err))
		return empty
	}
	source := ""
	if proxy.DeepLinkUsesRvsubPath(url) {
		source = "rvsub"
	}
	a.log.Info("[ССЫЛКА] интерфейс забрал ссылку из очереди")
	return map[string]string{"payload": payload, "source": source, "kind": proxy.DeepLinkKindSubscription}
}

// HandleDeepLink decrypts a resultv:// URL and forwards the decoded payload
// to the frontend, which routes it through the regular "Add subscription"
// flow (preview modal → user confirms → import). Called both from main() at
// startup and from the singleton messenger when a second instance is launched
// with a deep link.
func (a *App) HandleDeepLink(url string) {
	if a == nil || a.config == nil {
		a.QueueDeepLink(url)
		return
	}
	if !proxy.IsDeepLink(url) {
		return
	}
	a.log.Info("[ССЫЛКА] пришла ссылка resultv://")

	// Routing links skip the subscription decoder entirely — see
	// TakePendingDeepLink for why. Queue, raise the window, nudge the UI.
	if proxy.DeepLinkKind(url) == proxy.DeepLinkKindRouting {
		if _, perr := proxy.DecodeRoutingDeepLink(url); perr != nil {
			a.log.Error(fmt.Sprintf("Не удалось разобрать ссылку маршрутизации: %v", perr))
			if a.ctx != nil {
				wailsRuntime.EventsEmit(a.ctx, "deeplink:error", perr.Error())
			}
			return
		}
		a.QueueDeepLink(url)
		a.restoreMainWindow()
		if a.ctx == nil {
			return
		}
		wailsRuntime.EventsEmit(a.ctx, "deeplink:received", map[string]interface{}{
			"payload": url,
			"source":  "",
			"kind":    proxy.DeepLinkKindRouting,
		})
		a.log.Info("[ССЫЛКА] маршрутизация раскрыта, интерфейс позван")
		return
	}

	payload, err := proxy.DecodeDeepLink(url)
	if err != nil {
		a.log.Error(fmt.Sprintf("Не удалось обработать ссылку resultv://: %v", err))
		if a.ctx != nil {
			wailsRuntime.EventsEmit(a.ctx, "deeplink:error", err.Error())
		}
		return
	}

	// Сначала в очередь, потом окно и звонок интерфейсу: к моменту, когда он
	// придёт за ссылкой, она уже должна там лежать.
	a.QueueDeepLink(url)

	a.restoreMainWindow()

	if a.ctx == nil {
		return
	}

	source := ""
	if proxy.DeepLinkUsesRvsubPath(url) {
		source = "rvsub"
	}
	// Полезная нагрузка идёт и событием — на случай, если у интерфейса старые
	// биндинги и метода очереди он не знает.
	wailsRuntime.EventsEmit(a.ctx, "deeplink:received", map[string]interface{}{
		"payload": payload,
		"source":  source,
		"kind":    proxy.DeepLinkKindSubscription,
	})
	a.log.Info("[ССЫЛКА] раскрыта, интерфейс позван")
}

func (a *App) startup(ctx context.Context) {
	defer close(a.startupReady)
	a.ctx, a.cancel = context.WithCancel(ctx)
	go a.quitOnTermination()

	a.log.SetEmitter(func(eventName string, data any) {
		// Skip pushing per-connection log events over WebView2 IPC while the
		// window is hidden in tray. Entries are still kept in the logger ring
		// buffer and synced via GetLogs when the window becomes visible again.
		if a.trayHidden.Load() != 0 {
			return
		}
		wailsRuntime.EventsEmit(a.ctx, eventName, data)
	})

	a.log.Info("ResultV запускается...")

	// Install the persistent node-stat store before anything can resolve an
	// AUTO group; without it the package falls back to an in-memory store and
	// the history is lost on every launch.
	proxy.SetNodeStatStore(proxy.NewNodeStatStore(system.UserDataDir()))

	if err := system.RegisterResultVProtocol(); err != nil {
		a.log.Warning(fmt.Sprintf("[СИСТЕМА] Не удалось зарегистрировать resultv://: %v", err))
	}

	if err := system.MigrateLegacyUserData(); err != nil {
		a.log.Warning(fmt.Sprintf("[CONFIG] Ошибка миграции legacy-данных: %v", err))
	}

	// Recover OS networking even if the saved configuration can't be loaded.
	proxyManager := proxy.NewManager(a.log)
	proxyManager.Init(a.ctx)
	killSwitch := system.NewKillSwitch()
	a.leftoverDone = make(chan struct{})
	go a.recoverLeftovers(proxyManager, killSwitch)

	userDataPath := a.getUserDataPath()
	if !a.loadStartupConfig(userDataPath) {
		a.noTray.Store(true)
		return
	}
	initial := a.config.GetConfig()
	proxyManager.SetAdaptiveSmart(
		initial.RoutingRules.AdaptiveSmart,
		initial.RoutingRules.AdaptiveSmartMemoryOnly,
		initial.RoutingRules.AdaptiveSmartBlockBrowserDoH,
	)
	a.proxy = proxyManager
	a.killSwitch = killSwitch
	_ = a.proxy.SetSocks5Exit(initial.Settings.Socks5Exit)
	// The persistent server-IP pin cache uses the same key as the config.
	a.proxy.SetSecretCodec(a.crypto)
	go a.syncAutostartOnStartup()

	// Re-evaluate a live AUTO group's pick for as long as the app runs. Started
	// unconditionally and gated per tick (connected, on an AUTO member, setting
	// on) — see runAutoRecheckLoop for why one always-on loop beats starting
	// and stopping one per connection.
	go a.runAutoRecheckLoop()

	rootDir := a.getAppRootDir()
	a.initSmartBlockedDomains(userDataPath, rootDir)

	// Leftover kill-switch firewall rules from a crashed / force-killed prior
	// run are NOT silently cleared here (the old Disable() call was a no-op on a
	// fresh process anyway — in-memory state starts disabled). They are detected
	// via HasLeftoverRules and removed by recoverLeftovers (launched above),
	// bundled into the single startup UAC prompt when admin rights are needed.

	a.proxy.KillSwitchFirewallEngage = func(p proxy.ProxyConfig, dns []string) {
		// Allow EVERY backend IP pinned at connect time, not the raw domain: the
		// kill switch fires precisely when DNS is failing, so resolving the host
		// now would return nothing and the firewall ("no proxy IP to allow") would
		// never actually block — leaving the user unprotected on a real outage.
		// Allowing all backends (not just one) is required so that when sing-box
		// re-resolves the server domain and fails over to another CDN backend, the
		// firewall doesn't block it — otherwise the health probe through the new
		// backend fails and the kill switch can never disengage.
		seen := map[string]struct{}{}
		var hosts []string
		addHost := func(h string) {
			h = strings.TrimSpace(h)
			if h == "" || net.ParseIP(h) == nil {
				return
			}
			if _, dup := seen[h]; dup {
				return
			}
			seen[h] = struct{}{}
			hosts = append(hosts, fmt.Sprintf("%s:%d", h, p.Port))
		}
		for _, ip := range p.ResolvedIPs {
			addHost(ip)
		}
		addHost(p.ResolvedIP)
		addHost(p.IP) // no-op unless IP is already a literal
		addr := strings.Join(hosts, ",")
		if addr == "" {
			// No pinned literal (domain server, censored resolver) — fall back to
			// the raw host:port so the firewall layer can try to resolve it.
			addr = fmt.Sprintf("%s:%d", p.IP, p.Port)
		}
		if err := a.enableKillSwitchFirewall(addr, dns); err != nil {
			a.log.Warning(fmt.Sprintf("[KILL SWITCH] Не удалось включить фаервол при недоступности узла: %v", err))
		}
	}
	a.proxy.KillSwitchFirewallDisengage = func() {
		if a.killSwitch != nil && a.killSwitch.IsEnabled() {
			if err := a.killSwitch.Disable(); err != nil {
				a.log.Warning(fmt.Sprintf("[KILL SWITCH] Не удалось снять фаервол после восстановления узла: %v", err))
			} else {
				a.log.Info("[KILL SWITCH] Правила фаервола сняты (узел снова доступен)")
			}
		}
		st := a.proxy.GetStatus()
		if st.IsConnected && st.CurrentProxy != nil {
			cp := st.CurrentProxy
			if a.tray != nil {
				a.tray.SetConnectedProxy(a.resolveProxyID(*cp), fmt.Sprintf("%s:%d", cp.IP, cp.Port))
			}
			a.setWindowTitleConnected(*cp)
		}
	}

	a.netmon = system.NewNetMonitor(func(status system.NetworkStatus) {
		wailsRuntime.EventsEmit(a.ctx, "network:status", status)
		if status.Online {
			a.log.Info("[СЕТЬ] Интернет-соединение восстановлено")
			a.warmupAutoGroupAsync("")
		} else {
			a.log.Warning("[СЕТЬ] Интернет-соединение потеряно")
		}
	})
	// A roam (Wi-Fi -> phone hotspot, cable pulled) changes which physical
	// address probes must leave through, but not necessarily whether the
	// machine is online — so the status handler above would never fire. Without
	// this hook the LAN-bind cache keeps the dead address for up to its 30s TTL
	// and the AUTO sweep cache, keyed on that address, keeps serving rankings
	// measured over a link that no longer exists.
	a.netmon.SetInterfaceChangeHandler(func() {
		proxy.InvalidateLANBindCache()
		proxy.ResetAutoSweepCache()
		// Вердикты адаптивного Smart привязаны к сети, а не к машине: здесь
		// же меняется набор, которым он пользуется.
		if a.proxy != nil {
			a.proxy.NotifyNetworkChanged()
		}
		if a.log != nil {
			a.log.Info("[СЕТЬ] Изменился состав сетевых адресов — кэш bind-адреса и подбора AUTO сброшен")
		}
		a.warmupAutoGroupAsyncDelayed("", 500*time.Millisecond)
	})
	a.netmon.Start(a.ctx)
	if a.isAutoProxyID(initial.Settings.LastSelectedProxyID) {
		// Selected proxy is an AUTO group — warm it up immediately so startup
		// connect or the first click gets a warm cache.
		a.warmupAutoGroupAsync(initial.Settings.LastSelectedProxyID)
	} else {
		// If the selected server is a dual-relay cascade pair, warm its relay
		// cache right away in parallel with leftover cleanup and UI mount so
		// startup auto-connect gets a warm cache (0ms wait).
		a.warmupRelayPairAsync(initial.Settings.LastSelectedProxyID)
	}
	// Warm any remaining AUTO groups only after startup connect has had time
	// to finish (avoids contending with relay-pair cascade pings on pingEngineSem).
	a.warmupAutoGroupAsyncDelayed("", 6*time.Second)

	a.tray = system.NewTray(a.trayIcon, system.TrayCallbacks{
		OnShowWindow: func() {
			a.restoreMainWindow()
		},
		OnSelectProxy: func(proxyID string) {
			if err := a.setLastSelectedProxy(proxyID); err != nil {
				a.log.Warning(fmt.Sprintf("Не удалось сохранить выбор сервера в трее: %v", err))
			}
		},
		OnConnectSelected: func(proxyID string) {
			if err := a.connectFromTray(proxyID); err != nil {
				a.log.Error(fmt.Sprintf("Ошибка подключения из трея: %v", err))
			}
		},
		OnConnect: func() {
			cfg := a.config.GetConfig()
			last := cfg.Settings.LastSelectedProxyID
			if last == "" {
				a.log.Warning("Из трея запрошено подключение, но сервер не выбран")
				return
			}
			if err := a.connectFromTray(last); err != nil {
				a.log.Error(fmt.Sprintf("Ошибка подключения из трея: %v", err))
			}
		},
		OnDisconnect: func() {
			if err := a.Disconnect(); err != nil {
				a.log.Error(fmt.Sprintf("Ошибка отключения из трея: %v", err))
			}
		},
		OnQuit: func() {
			recordExit("quit requested from tray")
			a.markQuitRequested()
			wailsRuntime.Quit(a.ctx)
		},
		OnUnexpectedExit: func() {
			// Systray died without Stop() being called. If the window is
			// hidden to tray at this point, the app is unrecoverable
			// (no icon, no window, singleton mutex held). Exit so the
			// user can relaunch cleanly.
			a.stateMu.Lock()
			quit := a.quitRequested
			a.stateMu.Unlock()
			if !quit && a.trayHidden.Load() != 0 {
				a.log.Warning("Трей неожиданно завершился при скрытом окне — завершение процесса")
				time.Sleep(300 * time.Millisecond)
				recordExit("unexpected tray exit with hidden window")
				os.Exit(0)
			}
		},
	})
	if !a.tray.Start() {
		a.noTray.Store(true)
		a.log.Warning("[СИСТЕМА] Сессионная шина D-Bus недоступна — значка в трее не будет, закрытие окна завершит приложение")
	}
	a.refreshTrayProxyList()

	if system.DetectGPOConflict() {
		a.log.Warning("[СИСТЕМА] Обнаружен конфликт с групповой политикой (GPO). Настройки прокси могут быть переопределены.")
		wailsRuntime.EventsEmit(a.ctx, "system:gpo-conflict", true)
	}

	a.taskbarUnhook = system.StartTaskbarRestoreHook(a.ctx, system.TaskbarRestoreConfig{
		ClassName: system.WailsWindowClassResultV,
		IsHiddenToTray: func() bool {
			return a.trayHidden.Load() != 0
		},
		OnRestore: func() {
			a.restoreMainWindow()
		},
	})

	// NOTE: leftover recovery is launched ONCE, early in startup (right after the
	// kill switch is created) — see the `go a.recoverLeftovers()` above. A second
	// launch here used to double both the UAC prompt risk and the race surface
	// with the frontend auto-connect.

	if a.startInTray && !a.noTray.Load() {
		a.trayHidden.Store(1)
		wailsRuntime.WindowHide(a.ctx)
		go system.TrimProcessMemory()
	}

	a.stopControlCenter = a.startControlCenter()
	a.log.Success("ResultV готов к работе")

	// A link queued from argv stays queued: the frontend picks it up with
	// TakePendingDeepLink once it is mounted. Emitting it here raced the
	// bundle load — startup regularly won, and the cold-start link vanished.
}

func (a *App) shutdown(ctx context.Context) {
	recordExit("shutdown started")
	a.log.Info("ResultV завершает работу...")

	// Native Quit can reach shutdown without passing through markQuitRequested.
	// Block late window restores and release the singleton before teardown.
	a.markQuitRequested()
	if a.stopControlCenter != nil {
		a.stopControlCenter()
	}

	done := make(chan struct{})
	go func() {
		defer close(done)

		if a.taskbarUnhook != nil {
			a.taskbarUnhook()
			a.taskbarUnhook = nil
		}

		if a.netmon != nil {
			a.netmon.Stop()
		}

		// Revert OS-level network state FIRST, before the slower UI teardown
		// (tray.Stop waits up to 2s). If anything later hangs and trips the 10s
		// force-exit below, the system proxy / DNS / tun are already restored —
		// the user is never left without internet.
		//
		// Use RemoveLeftoverRules (not Disable) — it deletes all firewall rules
		// regardless of in-memory state and self-elevates via UAC when admin
		// rights are needed. This covers stale flags, toggle-off races, and the
		// non-admin relaunch after a kill-switch crash. Gate it on
		// HasLeftoverRules (one netsh query, ~150ms): the unconditional sweep
		// was ~20 serial netsh spawns on EVERY quit — seconds of delay before
		// the network-critical DNS/route cleanup in proxy.Shutdown below — and
		// on a non-admin instance it fired a pointless UAC prompt. _BlockAll is
		// the only rule that severs traffic; stray allow rules are harmless.
		if a.killSwitch != nil && a.killSwitch.HasLeftoverRules() {
			_ = a.killSwitch.RemoveLeftoverRules()
		}

		if a.proxy != nil {
			a.proxy.Shutdown()
		}

		if a.tray != nil {
			a.tray.Stop()
		}

		if a.cancel != nil {
			a.cancel()
		}
	}()

	select {
	case <-done:
		recordExit("shutdown finished")
	case <-time.After(10 * time.Second):
		// Shutdown hung (likely sing-box instance.Close() blocking) — force exit
		// so the singleton mutex is released and the user can relaunch.
		a.log.Warning("Завершение зависло — принудительный выход")
		dumpAllGoroutines("shutdown-hang")
		recordExit("shutdown timed out")
		os.Exit(0)
	}
}

func (a *App) BeforeClose(ctx context.Context) bool {
	a.stateMu.Lock()
	quitRequested := a.quitRequested
	a.stateMu.Unlock()
	if quitRequested || a.noTray.Load() {
		return false
	}
	a.trayHidden.Store(1)
	wailsRuntime.WindowHide(ctx)
	go system.TrimProcessMemory()
	return true
}

func (a *App) loadStartupConfig(userDataPath string) bool {
	a.log.Info(fmt.Sprintf("[CONFIG] UserDataDir: %s", userDataPath))
	unavailable := "unavailable"

	cs, err := config.NewCryptoService(userDataPath)
	if err != nil {
		a.log.Error(fmt.Sprintf("Ошибка инициализации шифрования: %v", err))
		a.configNotice.Store(&unavailable)
		return false
	}
	if src := cs.KeySource(); src != "" {
		a.log.Info(fmt.Sprintf("[CONFIG] Key source: %s", src))
	}

	manager := config.NewManager(cs)
	if err := manager.Init(userDataPath); err != nil {
		a.log.Error(fmt.Sprintf("Ошибка загрузки конфигурации: %v", err))
		a.configNotice.Store(&unavailable)
		return false
	}
	a.crypto = cs
	a.config = manager
	profiles := len(manager.GetConfig().Proxies)
	switch recovery := manager.Recovery(); {
	case recovery == config.RecoveryRestored:
		a.log.Warning(fmt.Sprintf("[CONFIG] Файл настроек не прочитался: восстановлена копия прошлого запуска, профилей %d. Нечитаемый файл сохранён рядом", profiles))
	case recovery == config.RecoveryReset:
		a.log.Warning("[CONFIG] Файл настроек не прочитался, резервной копии нет: запуск с настройками по умолчанию. Нечитаемый файл сохранён рядом")
	case manager.WasCreatedFresh():
		a.log.Info("[CONFIG] Файл конфигурации не найден, используется новый профиль")
	default:
		a.log.Success(fmt.Sprintf("[CONFIG] Конфигурация загружена с диска: профилей %d", profiles))
	}
	if recovery := string(manager.Recovery()); recovery != "" {
		a.configNotice.Store(&recovery)
	}

	a.seedChangelogVersionOnFreshInstall()
	a.applyResumeMode()
	a.applyConnectOnStartup()
	return true
}

// TakeConfigStartupNotice hands the UI, once, what happened to the stored
// config on this start; empty when it loaded normally.
func (a *App) TakeConfigStartupNotice() string {
	if a.startupReady != nil {
		<-a.startupReady
	}
	if notice := a.configNotice.Swap(nil); notice != nil {
		return *notice
	}
	return ""
}

func (a *App) GetConfig() (config.AppConfig, error) {
	// Wails starts the UI and the startup callback independently.
	if a.startupReady != nil {
		<-a.startupReady
	}
	if a.config == nil {
		return config.AppConfig{}, errors.New("конфигурация недоступна, подробности в журнале")
	}
	cfg := a.config.GetConfig()
	if a.log != nil {
		a.log.Info(fmt.Sprintf("[CONFIG] GetConfig: профилей %d", len(cfg.Proxies)))
	}
	return appConfigForUI(cfg), nil
}

func (a *App) SaveConfig(cfg config.AppConfig) error {
	if a.config == nil {
		return fmt.Errorf("config manager not initialized")
	}

	existing := a.config.GetConfig()
	if cfg.Subscriptions == nil || (len(cfg.Subscriptions) == 0 && len(existing.Subscriptions) > 0) {
		cfg.Subscriptions = existing.Subscriptions
	}
	// The frontend holds the settings it loaded at startup; AckChangelog has
	// moved this field on since, and a stale copy would bring the notes back.
	cfg.Settings.LastChangelogVersion = existing.Settings.LastChangelogVersion
	cfg.RoutingRules = keepBackendRouting(cfg.RoutingRules, existing.RoutingRules)
	if err := a.config.SaveConfig(cfg); err != nil {
		a.log.Error(fmt.Sprintf("Ошибка сохранения конфигурации: %v", err))
		return err
	}
	if cfg.Settings.LastSelectedProxyID != existing.Settings.LastSelectedProxyID {
		a.warmupAutoGroupAsync(cfg.Settings.LastSelectedProxyID)
	}
	a.log.Success("Конфигурация сохранена")
	return nil
}

// SaveSettings stores the settings alone: the UI's copy of the profiles and
// rules may be stale and must not replace the stored ones.
func (a *App) SaveSettings(settings config.AppSettings) error {
	if a.config == nil {
		return fmt.Errorf("config manager not initialized")
	}
	prevSelected := a.config.GetConfig().Settings.LastSelectedProxyID
	settings.LastChangelogVersion = a.config.GetConfig().Settings.LastChangelogVersion
	if err := a.config.UpdateSettings(settings); err != nil {
		a.log.Error(fmt.Sprintf("Ошибка сохранения конфигурации: %v", err))
		return err
	}
	if settings.LastSelectedProxyID != prevSelected {
		a.warmupAutoGroupAsync(settings.LastSelectedProxyID)
	}
	a.log.Success("Конфигурация сохранена")
	return nil
}

// keepBackendRouting puts back what only the backend changes. The UI sends the
// routing rules it loaded at startup with every change of its own, and by then
// its copy of profiles and lists is stale: a deleted profile would come back.
func keepBackendRouting(incoming, stored config.RoutingRules) config.RoutingRules {
	incoming.Profiles = stored.Profiles
	incoming.ActiveProfileID = stored.ActiveProfileID
	incoming.RoutingLists = stored.RoutingLists
	return incoming
}

func personalRouting(rules config.RoutingRules) proxy.PersonalRouting {
	return proxy.PersonalRouting{
		SmartVPNSites:    rules.CustomBlockedDomains,
		SmartDirectSites: rules.SmartDirectSites,
		SmartDirectApps:  rules.SmartDirectApps,
		GlobalVPNSites:   rules.GlobalVPNSites,
		GlobalVPNApps:    rules.GlobalVPNApps,
	}
}

func (a *App) Connect(proxyDTO proxy.ProxyConfig, rules config.RoutingRules,
	killSwitch bool) (proxy.ConnectResultDTO, error) {

	if a.proxy == nil {
		return proxy.ConnectResultDTO{Success: false, Message: "Proxy manager not initialized"}, nil
	}

	cfg := a.config.GetConfig()
	mode := proxy.ProxyMode(cfg.Settings.Mode)
	dnsServers := append([]string(nil), cfg.Settings.DNSServers...)
	if fromProxy := dnsServersFromProxyExtra(proxyDTO); len(fromProxy) > 0 {
		dnsServers = fromProxy
	}
	a.proxy.SetTunStack(cfg.Settings.EffectiveTunStack())
	a.proxy.SetAdaptiveSmart(
		rules.AdaptiveSmart,
		rules.AdaptiveSmartMemoryOnly,
		rules.AdaptiveSmartBlockBrowserDoH,
	)

	result := a.proxy.Connect(
		a.ctx,
		proxyDTO,
		mode,
		proxy.RoutingMode(rules.Mode),
		rules.Whitelist,
		rules.AppWhitelist,
		rules.AppForceVPN,
		killSwitch,
		cfg.Settings.LocalPort,
		cfg.Settings.ListenLAN,
		dnsServers,
		cfg.Settings.TunIPv4,
		"",
		cfg.Settings.EffectiveDNSLeakProtection(),
		cfg.Settings.EnableIPv6,
		personalRouting(rules),
	)

	if result.Success {
		if cfg.Settings.LegacySocks5ExitArmed {
			if err := a.config.ClearSocks5ExitPreviewGuard(); err != nil {
				a.log.Warning("Не удалось сохранить подтверждение нового режима SOCKS5")
			}
		}
		serverName := fmt.Sprintf("%s:%d", proxyDTO.IP, proxyDTO.Port)
		if a.tray != nil {
			a.tray.SetConnectedProxy(a.resolveProxyID(proxyDTO), serverName)
		}
		a.setWindowTitleConnected(proxyDTO)
		wailsRuntime.EventsEmit(a.ctx, "proxy:connected", proxyDTO)
		a.startUDPRelayProbe(proxyDTO, mode)
		a.startThroughputProbe(proxyDTO)
		if a.proxy.Socks5ExitActive() {
			go a.runSocks5ExitCheck("connect")
		}
	}

	return result, nil
}

// udpRelayProbeDelay lets routing and DNS settle after connect before the
// probe fires. Connect already waited for the post-start health probe, so the
// tunnel is up; this only avoids racing the first seconds of rule indexing.
const udpRelayProbeDelay = 2 * time.Second

// udpRelayProbeBudget bounds the whole check. Two STUN targets at 4s each is
// the worst case for a node that black-holes UDP, and nothing downstream waits
// on this, so a generous ceiling costs the user nothing.
const udpRelayProbeBudget = 12 * time.Second

// startUDPRelayProbe answers, in the background, whether the node just
// connected can carry UDP at all.
//
// This is a property no other check in the app measures: a VLESS server on
// flow=xtls-rprx-vision refuses plain UDP outright, and some servers firewall
// it, so a node can pass every TCP/TLS/QUIC probe and still be unable to hold
// a Discord call. Deliberately advisory — the verdict is logged, remembered
// and pushed to the UI, but never fails a connect: most traffic never needs
// UDP, and demoting an otherwise healthy node over it would be worse than the
// symptom.
func (a *App) startUDPRelayProbe(proxyDTO proxy.ProxyConfig, mode proxy.ProxyMode) {
	if a.proxy == nil || mode != proxy.ProxyModeTunnel {
		return
	}
	id := a.resolveProxyID(proxyDTO)
	label := a.resolveProxyDisplayName(proxyDTO)
	session := a.proxy.CurrentSession()

	go func() {
		select {
		case <-time.After(udpRelayProbeDelay):
		case <-a.ctx.Done():
			return
		}
		ctx, cancel := context.WithTimeout(a.ctx, udpRelayProbeBudget)
		defer cancel()

		res := a.proxy.ProbeUDPRelayNow(ctx, session)
		if res.Reason == proxy.ProbeSessionChanged || strings.HasPrefix(res.Reason, "probe cancelled") {
			return
		}
		// AutoNodeKeyOf, not the config id: NodeStat is keyed by AutoNodeKey
		// everywhere else, and for an AUTO member `id` is the GROUP head's id
		// (ResolveAutoCandidates stamps it), so recording under it filed every
		// member's verdict under one key that no scorer ever reads. `id` stays
		// the identifier for the UI event below — the frontend keys rows by
		// config id and knows nothing about node keys.
		proxy.RecordUDPRelayOutcome(proxy.AutoNodeKeyOf(proxyDTO), res.OK)

		if a.log != nil {
			if res.OK && a.proxy.Socks5ExitCoversAllVPN() {
				a.log.Info(fmt.Sprintf("[UDP] %s: UDP проходит через узел (%s, %d мс); трафик VPN идёт через SOCKS5, звонки зависят от UDP выхода", label, res.Target, res.LatencyMs))
			} else if res.OK {
				a.log.Info(fmt.Sprintf("[UDP] %s: UDP проходит через узел (%s, %d мс) — голос Discord будет работать", label, res.Target, res.LatencyMs))
			} else {
				a.log.Warning(fmt.Sprintf("[UDP] %s: узел не пропускает UDP (%s). Звонки и демонстрации Discord на этом сервере работать не будут — выберите другой узел", label, res.Reason))
			}
		}
		wailsRuntime.EventsEmit(a.ctx, "proxy:udp-relay", map[string]interface{}{
			"proxyId":   id,
			"ok":        res.OK,
			"latencyMs": res.LatencyMs,
		})
	}()
}

// throughputProbeDelay starts the download after the UDP probe's own budget
// has expired. Both measure the same session through the same inbound, and a
// STUN exchange racing a half-megabyte transfer would give each of them the
// other's interference to report.
const throughputProbeDelay = udpRelayProbeDelay + udpRelayProbeBudget

// throughputProbeBudget bounds the whole measurement. Generous on purpose: on
// a genuinely slow node the transfer taking a while IS the result, and cutting
// it short would record the deadline instead of the link.
const throughputProbeBudget = 20 * time.Second

// startThroughputProbe measures, in the background, how fast the node just
// connected actually moves bytes, and remembers it against that node.
//
// This is the one input to selection that cannot come from a sweep: measuring
// a candidate's throughput would mean speaking its full protocol, i.e. running
// an engine per candidate. Measuring the node in use costs one small download
// and turns "we have used this node before" into a number the next ranking can
// weigh — which is how a congested node with a short path stops beating a free
// one slightly further away.
//
// Advisory, exactly like the UDP probe: a failed measurement is simply not
// recorded. RecordThroughputOutcome drops non-positive rates, so a node that
// could not be measured stays unmeasured rather than acquiring a "0 KB/s"
// record that scoring would read as the slowest node in the group.
func (a *App) startThroughputProbe(proxyDTO proxy.ProxyConfig) {
	if a.proxy == nil {
		return
	}
	key := proxy.AutoNodeKeyOf(proxyDTO)
	label := a.resolveProxyDisplayName(proxyDTO)
	session := a.proxy.CurrentSession()

	go func() {
		select {
		case <-time.After(throughputProbeDelay):
		case <-a.ctx.Done():
			return
		}
		ctx, cancel := context.WithTimeout(a.ctx, throughputProbeBudget)
		defer cancel()

		res := a.proxy.ProbeThroughputNow(ctx, session)
		if !res.OK {
			// Not a warning: the user has no action to take, and a node we
			// failed to measure is treated as unmeasured, not as slow.
			if a.log != nil && res.Reason != proxy.ProbeSessionChanged {
				a.log.Info(fmt.Sprintf("[СКОРОСТЬ] %s: замер не удался (%s) — на подбор не влияет", label, res.Reason))
			}
			return
		}
		proxy.RecordThroughputOutcome(key, res.KBps)
		if a.log != nil {
			a.log.Info(fmt.Sprintf("[СКОРОСТЬ] %s: %.1f Мбит/с через узел — учтено в подборе",
				label, res.KBps*8/1024))
		}
	}()
}

func dnsServersFromProxyExtra(proxyDTO proxy.ProxyConfig) []string {
	if len(proxyDTO.Extra) == 0 {
		return nil
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(proxyDTO.Extra, &extra); err != nil || extra == nil {
		return nil
	}
	readList := func(key string) []string {
		v, ok := extra[key]
		if !ok || v == nil {
			return nil
		}
		out := []string{}
		switch t := v.(type) {
		case []interface{}:
			for _, item := range t {
				s := strings.TrimSpace(fmt.Sprint(item))
				if s != "" {
					out = append(out, s)
				}
			}
		case []string:
			for _, item := range t {
				s := strings.TrimSpace(item)
				if s != "" {
					out = append(out, s)
				}
			}
		case string:
			for _, part := range strings.Split(t, ",") {
				s := strings.TrimSpace(part)
				if s != "" {
					out = append(out, s)
				}
			}
		}
		if len(out) == 0 {
			return nil
		}
		seen := make(map[string]struct{}, len(out))
		uniq := make([]string, 0, len(out))
		for _, s := range out {
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			uniq = append(uniq, s)
		}
		return uniq
	}
	if v := readList("dns_servers"); len(v) > 0 {
		return v
	}
	if v := readList("dns"); len(v) > 0 {
		return v
	}
	return nil
}

func (a *App) CancelConnect() {
	if a.proxy != nil {
		a.proxy.CancelConnect()
	}
}

func (a *App) Disconnect() error {
	if a.proxy == nil {
		return nil
	}
	// Tear down the proxy session and any active kill-switch firewall rules
	// concurrently so a broken-server disconnect does not stack firewall
	// cleanup after engine/DNS teardown.
	var (
		err  error
		derr error
		ksMs int64
		wg   sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		err = a.proxy.Disconnect()
	}()
	if a.killSwitch != nil && a.killSwitch.IsEnabled() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.Now()
			derr = a.killSwitch.Disable()
			ksMs = time.Since(t).Milliseconds()
		}()
	}
	wg.Wait()

	if derr != nil {
		a.log.Error(fmt.Sprintf("[KILL SWITCH] Ошибка снятия правил фаервола при отключении: %v", derr))
	} else if ksMs > 0 {
		a.log.Info(fmt.Sprintf("[KILL SWITCH] Тайминг снятия фаервола: %dms", ksMs))
	}
	if err == nil {
		if a.tray != nil {
			a.tray.SetDisconnected()
		}
		a.setWindowTitleDisconnected()
		wailsRuntime.EventsEmit(a.ctx, "proxy:disconnected", nil)
	}
	return err
}

func (a *App) GetStatus() proxy.StatusDTO {
	if a.proxy == nil {
		return proxy.StatusDTO{Mode: proxy.ProxyModeProxy}
	}
	return a.proxy.GetStatus()
}

// LeftoverReport describes OS-level network state left behind by a previous run
// that exited without cleanup (crash / force-kill via Task Manager). When
// NeedsElevation is false the listed leftovers were removed; when true they
// were only DETECTED — removing them needs admin rights the process lacks, and
// the frontend offers a "restart as admin to clean up" button instead of the
// old surprise mid-startup UAC prompt (which raced the auto-connect and was
// routinely dismissed, leaving a stale default route that caused false
// kill-switch trips).
type LeftoverReport struct {
	Proxy          bool `json:"proxy"`
	DNS            bool `json:"dns"`
	Tun            bool `json:"tun"`
	Firewall       bool `json:"firewall"`
	NeedsElevation bool `json:"needsElevation"`
}

// Any reports whether any leftover was detected.
func (r LeftoverReport) Any() bool { return r.Proxy || r.DNS || r.Tun || r.Firewall }

// recoverLeftovers reverts OS-level network state stranded by a prior unclean
// exit (crash / force-kill): a leftover sing-tun adapter still holding the
// default route (the dominant tunnel-mode "no internet" cause), an un-restored
// DNS override, a stale system proxy, and kill-switch firewall rules. It runs
// in Go at startup with NO UI dependency.
//
// Cleanup that fits the current privileges runs immediately (system proxy never
// needs admin; everything runs directly when elevated). Leftovers that need
// admin while we are NOT elevated are no longer cleaned via a surprise UAC —
// they are reported with NeedsElevation=true and the frontend asks the user to
// restart elevated (RestartAsAdmin); the elevated instance then cleans them on
// ITS startup pass and shows the normal notice.
func (a *App) recoverLeftovers(proxyManager *proxy.Manager, killSwitch system.KillSwitch) {
	// Signal the background Smart-list refresh that OS network state (notably the
	// DNS override) has been restored, on every return path. Closed even when
	// nothing needed cleaning — the refresh just stops waiting and proceeds.
	if a.leftoverDone != nil {
		defer close(a.leftoverDone)
	}

	rep := LeftoverReport{}

	// Run firewall leftover check concurrently with proxy/DNS/TUN recovery so
	// `netsh advfirewall show rule` does not add sequential delay to startup
	// auto-connect waiting on a.leftoverDone.
	var (
		scan       proxy.LeftoverScan
		hasFWLeft  bool
		recoverWG  sync.WaitGroup
	)
	recoverWG.Add(2)
	go func() {
		defer recoverWG.Done()
		scan = proxyManager.RecoverSystemLeftovers()
	}()
	go func() {
		defer recoverWG.Done()
		hasFWLeft = killSwitch.HasLeftoverRules()
	}()
	recoverWG.Wait()

	rep.Proxy, rep.DNS, rep.Tun = scan.Proxy, scan.DNS, scan.Tun
	rep.NeedsElevation = scan.NeedsElevation

	if hasFWLeft {
		rep.Firewall = true
		if system.IsAdmin() {
			if err := killSwitch.RemoveLeftoverRules(); err != nil {
				a.log.Warning(fmt.Sprintf("[KILL SWITCH] Ошибка снятия остаточных правил фаервола: %v", err))
			}
		} else {
			// Leftover WFP rules block traffic and need admin to delete. Same
			// policy as DNS/tun: ask for an explicit elevated restart instead of
			// auto-firing UAC.
			rep.NeedsElevation = true
		}
	}

	if !rep.Any() {
		return
	}
	if rep.NeedsElevation {
		a.log.Warning(fmt.Sprintf("[СИСТЕМА] Обнаружены остатки прошлого сеанса, для очистки нужны права администратора: proxy=%v dns=%v tun=%v firewall=%v — перезапустите приложение от имени администратора",
			rep.Proxy, rep.DNS, rep.Tun, rep.Firewall))
	} else {
		a.log.Warning(fmt.Sprintf("[СИСТЕМА] Сняты остатки прошлого сеанса (некорректное завершение): proxy=%v dns=%v tun=%v firewall=%v",
			rep.Proxy, rep.DNS, rep.Tun, rep.Firewall))
	}
	a.leftoverMu.Lock()
	a.leftoverReport = rep
	a.leftoverMu.Unlock()
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "leftovers:recovered", rep)
	}
}

// GetLeftoverRecoveryReport returns the report of leftovers that
// startup recovery cleaned. The frontend pulls this on mount to show a one-time
// notice; the "leftovers:recovered" event covers the case where recovery
// finishes after the frontend has already mounted.
func (a *App) GetLeftoverRecoveryReport() map[string]bool {
	a.leftoverMu.Lock()
	defer a.leftoverMu.Unlock()
	return map[string]bool{
		"proxy":          a.leftoverReport.Proxy,
		"dns":            a.leftoverReport.DNS,
		"tun":            a.leftoverReport.Tun,
		"firewall":       a.leftoverReport.Firewall,
		"needsElevation": a.leftoverReport.NeedsElevation,
	}
}

// ResetLeftoverReport clears the report of leftovers that
// startup recovery cleaned. Called by the frontend once the notice is displayed.
func (a *App) ResetLeftoverReport() string {
	a.leftoverMu.Lock()
	defer a.leftoverMu.Unlock()
	a.leftoverReport = LeftoverReport{}
	return "ok"
}

func (a *App) SetMode(mode string) error {
	result, err := a.ApplyMode(mode)
	if err != nil {
		return err
	}
	if !result.Success {
		return errors.New(result.Message)
	}
	return nil
}

func (a *App) ApplyMode(mode string) (proxy.ConnectResultDTO, error) {
	if mode != string(proxy.ProxyModeProxy) && mode != string(proxy.ProxyModeTunnel) {
		return proxy.ConnectResultDTO{
			Success: false,
			Message: fmt.Sprintf("неподдерживаемый режим: %s", mode),
		}, nil
	}
	if a.config == nil {
		return proxy.ConnectResultDTO{Success: false, Message: "config manager not initialized"}, nil
	}
	if a.proxy == nil {
		return proxy.ConnectResultDTO{Success: false, Message: "proxy manager not initialized"}, nil
	}
	// Without rights the tunnel attempt is doomed: refuse before tearing down
	// the live session, instead of failing and reconnecting it in proxy mode.
	if mode == string(proxy.ProxyModeTunnel) && !system.IsAdmin() && a.proxy.GetStatus().CurrentProxy != nil {
		return proxy.ConnectResultDTO{
			Success:      false,
			Message:      "Для tunnel режима нужны права администратора",
			TunnelFailed: true,
			Reason:       "administrator privileges required",
			ErrorCode:    proxy.ConnectErrorTunPrivileges,
		}, nil
	}

	// Notify popup + main frontend of the final state once the function
	// returns. ApplyMode has multiple terminal branches (success, cancelled,
	// rollback-success, rollback-failed); doing this in defer guarantees
	// neither surface gets stuck on stale mode/state regardless of which
	// branch we exited through. The config emit uses the latest snapshot
	// from disk, which reflects any rollback that happened above.
	defer func() {
		if a.ctx != nil {
			wailsRuntime.EventsEmit(a.ctx, "config:updated", appConfigForUI(a.config.GetConfig()))
		}
	}()

	cfg := a.config.GetConfig()
	previousMode := cfg.Settings.Mode
	cfg.Settings.Mode = mode
	if err := a.config.SaveConfig(cfg); err != nil {
		a.log.Error(fmt.Sprintf("Ошибка сохранения режима: %v", err))
		return proxy.ConnectResultDTO{Success: false, Message: fmt.Sprintf("Ошибка сохранения режима: %v", err)}, nil
	}

	status := a.proxy.GetStatus()
	if status.CurrentProxy != nil {
		prevProxy := *status.CurrentProxy
		modeSwitchDNS := append([]string(nil), cfg.Settings.DNSServers...)
		if fromProxy := dnsServersFromProxyExtra(prevProxy); len(fromProxy) > 0 {
			modeSwitchDNS = fromProxy
		}
		a.proxy.SetTunStack(cfg.Settings.EffectiveTunStack())
		a.proxy.SetAdaptiveSmart(
			cfg.RoutingRules.AdaptiveSmart,
			cfg.RoutingRules.AdaptiveSmartMemoryOnly,
			cfg.RoutingRules.AdaptiveSmartBlockBrowserDoH,
		)
		result := a.proxy.Connect(
			a.ctx,
			prevProxy,
			proxy.ProxyMode(mode),
			proxy.RoutingMode(cfg.RoutingRules.Mode),
			cfg.RoutingRules.Whitelist,
			cfg.RoutingRules.AppWhitelist,
			cfg.RoutingRules.AppForceVPN,
			cfg.Settings.KillSwitch,
			cfg.Settings.LocalPort,
			cfg.Settings.ListenLAN,
			modeSwitchDNS,
			cfg.Settings.TunIPv4,
			"",
			cfg.Settings.EffectiveDNSLeakProtection(),
			cfg.Settings.EnableIPv6,
			personalRouting(cfg.RoutingRules),
		)
		if result.Success {
			serverName := fmt.Sprintf("%s:%d", status.CurrentProxy.IP, status.CurrentProxy.Port)
			if a.tray != nil {
				a.tray.SetConnectedProxy(a.resolveProxyID(*status.CurrentProxy), serverName)
			}
			a.setWindowTitleConnected(*status.CurrentProxy)
			wailsRuntime.EventsEmit(a.ctx, "proxy:connected", *status.CurrentProxy)
		} else if result.ErrorCode == "cancelled" {
			// User explicitly cancelled the connect (Disconnect/CancelConnect).
			// Do NOT rollback to the previous mode — that would silently
			// reconnect behind the user's back. Restore the saved mode value
			// to keep config consistent with "disconnected" state and emit a
			// disconnect event so the UI/tray stay in sync.
			cfg.Settings.Mode = previousMode
			_ = a.config.SaveConfig(cfg)
			if a.tray != nil {
				a.tray.SetDisconnected()
			}
			a.setWindowTitleDisconnected()
			wailsRuntime.EventsEmit(a.ctx, "proxy:disconnected", nil)
		} else if !result.FallbackUsed {

			cfg.Settings.Mode = previousMode
			_ = a.config.SaveConfig(cfg)
			rollback := a.proxy.Connect(
				a.ctx,
				prevProxy,
				proxy.ProxyMode(previousMode),
				proxy.RoutingMode(cfg.RoutingRules.Mode),
				cfg.RoutingRules.Whitelist,
				cfg.RoutingRules.AppWhitelist,
				cfg.RoutingRules.AppForceVPN,
				cfg.Settings.KillSwitch,
				cfg.Settings.LocalPort,
				cfg.Settings.ListenLAN,
				modeSwitchDNS,
				cfg.Settings.TunIPv4,
				"",
				cfg.Settings.EffectiveDNSLeakProtection(),
				cfg.Settings.EnableIPv6,
				personalRouting(cfg.RoutingRules),
			)
			if rollback.Success {
				if a.tray != nil {
					a.tray.SetConnectedProxy(a.resolveProxyID(prevProxy), fmt.Sprintf("%s:%d", prevProxy.IP, prevProxy.Port))
				}
				a.setWindowTitleConnected(prevProxy)
				wailsRuntime.EventsEmit(a.ctx, "proxy:connected", prevProxy)
			} else {
				if a.tray != nil {
					a.tray.SetDisconnected()
				}
				a.setWindowTitleDisconnected()
				wailsRuntime.EventsEmit(a.ctx, "proxy:disconnected", nil)
			}
		}
		return result, nil
	}

	if err := a.proxy.SetMode(proxy.ProxyMode(mode)); err != nil {
		return proxy.ConnectResultDTO{Success: false, Message: fmt.Sprintf("Ошибка применения режима: %v", err)}, nil
	}
	return proxy.ConnectResultDTO{Success: true, Message: "Режим сохранен"}, nil
}

func (a *App) GetMode() string {
	if a.proxy == nil {
		return "proxy"
	}
	return string(a.proxy.GetMode())
}

// nodeByID finds one proxy entry and copies it into the shape the engine
// builders take.
//
// The whole entry travels on purpose: the http_* ping types build a real
// outbound through buildOutbounds, which reads URI, Extra and credentials.
// Rebuilding the node from ip+port would be guesswork, and it breaks outright
// on a subscription where several nodes share one address.
func nodeByID(entries []config.ProxyEntry, id string) (proxy.ProxyConfig, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return proxy.ProxyConfig{}, false
	}
	for i := range entries {
		if entries[i].ID != id {
			continue
		}
		e := entries[i]
		return proxy.PingConfigFromEntry(e), true
	}
	return proxy.ProxyConfig{}, false
}

// pingOptionsFromSettings resolves the stored settings into one measurement's
// parameters, applying every default and clamp on the way.
func pingOptionsFromSettings(s config.AppSettings) proxy.PingOptions {
	pingType := s.EffectivePingType()
	method := ""
	switch pingType {
	case config.PingTypeHTTPGet:
		method = http.MethodGet
	case config.PingTypeHTTPHead:
		method = http.MethodHead
	}
	return proxy.PingOptions{
		Type:    pingType,
		URL:     s.EffectivePingTestURL(),
		Method:  method,
		Timeout: s.EffectivePingTimeout(),
		AntiDPI: s.EffectivePingAntiDPI(),
	}
}

func (a *App) PingProxy(id string, ip string, port int, proxyType string) proxy.PingResultDTO {
	if a.proxy == nil && a.relayPingOverride == nil {
		return proxy.PingResultDTO{}
	}
	var (
		opts  proxy.PingOptions
		node  proxy.ProxyConfig
		entry config.ProxyEntry
		found bool
	)
	if a.config != nil {
		cfg := a.config.GetConfig()
		opts = pingOptionsFromSettings(cfg.Settings)
		// Copy the entry out immediately: GetConfig hands back shared slices
		// and holding one past this call is not safe.
		for i := range cfg.Proxies {
			if cfg.Proxies[i].ID == strings.TrimSpace(id) {
				entry = cfg.Proxies[i]
				node = proxy.PingConfigFromEntry(entry)
				found = true
				break
			}
		}
	} else {
		opts = pingOptionsFromSettings(config.AppSettings{})
	}
	if found {
		if endpoints := proxy.RelayEntriesFromEntry(entry); len(endpoints) >= 2 {
			res, _ := a.pingRelayPair(entry.ID, endpoints, opts)
			return res
		}
	}
	if a.proxy == nil {
		return proxy.PingResultDTO{}
	}
	return a.proxy.Ping(ip, port, proxyType, node, opts)
}

func (a *App) GetLogs(page, size int) logger.LogPage {
	return a.log.GetLogs(page, size)
}

// enableKillSwitchFirewall installs OS firewall rules for kill switch when a proxy
// address is known. Caller supplies host:port (IP or resolvable name per platform).
func (a *App) enableKillSwitchFirewall(proxyAddr string, dnsServers []string) error {
	if a.killSwitch == nil || strings.TrimSpace(proxyAddr) == "" {
		return nil
	}
	if err := a.killSwitch.Enable(proxyAddr, dnsServers); err != nil {
		return err
	}
	if a.tray != nil {
		a.tray.SetKillSwitchActive()
	}
	a.setWindowTitleKillSwitch()
	a.log.Warning("[KILL SWITCH] Активирована полная блокировка интернета (firewall)")
	return nil
}

func (a *App) ToggleKillSwitch(enable bool) error {
	if a.proxy == nil {
		return fmt.Errorf("proxy manager not initialized")
	}

	if enable && a.killSwitch != nil {
		// OS firewall engages only when the health watchdog detects an unreachable
		// upstream during an active session — not when toggling this setting.
		a.log.Info("[KILL SWITCH] Включено; блокировка фаервола только если узел станет недоступен во время сессии.")
	}

	if !enable && a.killSwitch != nil && a.killSwitch.IsEnabled() {
		if err := a.killSwitch.Disable(); err != nil {
			a.log.Error(fmt.Sprintf("[KILL SWITCH] Ошибка отключения: %v", err))
		}
		a.log.Info("[KILL SWITCH] Деактивирован")
	}

	return a.proxy.ToggleKillSwitch(enable)
}

func (a *App) SetAutostart(enable bool) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("getting executable path: %w", err)
	}
	_, alwaysAdmin := a.currentSettingsAutostart()
	if err := syncAutostart(exe, enable, alwaysAdmin); err != nil {
		a.log.Error(fmt.Sprintf("[СИСТЕМА] Ошибка изменения автозапуска: %v", err))
		return err
	}
	if enable {
		a.log.Success("[СИСТЕМА] Автозапуск включен")
	} else {
		a.log.Info("[СИСТЕМА] Автозапуск отключен")
	}
	return nil
}

func (a *App) IsAutostartEnabled() bool {
	return system.IsAutostartEnabled()
}

func (a *App) UpdateRules(rules config.RoutingRules) error {
	if a.config == nil {
		return fmt.Errorf("config manager not initialized")
	}
	rules = keepBackendRouting(rules, a.config.GetConfig().RoutingRules)
	if err := a.config.UpdateRoutingRules(rules); err != nil {
		return err
	}
	if a.proxy == nil {
		return nil
	}
	// Кастомные «сайты через VPN» живут в Router независимо от состояния
	// подключения: применяем и в отключённом состоянии, чтобы следующий
	// Connect снапшотнул их в route вместе с block-листами.
	if r := a.proxy.GetRouter(); r != nil {
		r.SetCustomBlockedDomains(rules.CustomBlockedDomains)
	}
	// Адаптивный Smart передаётся отдельно от пользовательских списков.
	// Ставится до проверки подключения, чтобы выключенное приложение ушло в
	// следующий Connect с тем же значением, что видит пользователь.
	a.proxy.SetAdaptiveSmart(
		rules.AdaptiveSmart,
		rules.AdaptiveSmartMemoryOnly,
		rules.AdaptiveSmartBlockBrowserDoH,
	)

	// Без проверки IsConnected: пока предыдущая перезагрузка переподключается,
	// сессия формально лежит, и новые правила иначе потерялись бы.
	result := a.proxy.ReconnectWithRoutingRules(
		a.ctx,
		proxy.RoutingMode(rules.Mode),
		rules.Whitelist,
		rules.AppWhitelist,
		rules.AppForceVPN,
		personalRouting(rules),
	)
	if result.ErrorCode == proxy.ConnectErrorSuperseded || result.Message == "not connected" {
		return nil
	}
	status := a.proxy.GetStatus()
	if !result.Success || status.CurrentProxy == nil {
		a.log.Error(fmt.Sprintf("Ошибка применения правил маршрутизации: %s", result.Message))
		if a.tray != nil {
			a.tray.SetDisconnected()
		}
		a.setWindowTitleDisconnected()
		wailsRuntime.EventsEmit(a.ctx, "proxy:disconnected", nil)
		return fmt.Errorf("%s", result.Message)
	}

	cur := *status.CurrentProxy
	a.log.Info("[PROXY] Правила маршрутизации применены")
	if a.tray != nil {
		a.tray.SetConnectedProxy(a.resolveProxyID(cur), fmt.Sprintf("%s:%d", cur.IP, cur.Port))
	}
	a.setWindowTitleConnected(cur)
	wailsRuntime.EventsEmit(a.ctx, "proxy:connected", cur)
	return nil
}

// ExportConfig returns a password-encrypted RESULTPROXY2: payload. The
// password is enforced server-side (>= config.MinPasswordLength). UI must
// prompt the user; sending an empty / short string returns
// config.ErrPasswordTooShort.
func (a *App) ExportConfig(password string) (string, error) {
	if a.config == nil {
		return "", fmt.Errorf("config manager not initialized")
	}
	cfg := a.config.GetConfig()
	result, err := config.ExportConfig(cfg, password)
	if err != nil {
		// Warn-level: password validation failures are part of normal UX,
		// not bugs. The user-facing error message comes from the sentinel.
		a.log.Warning(fmt.Sprintf("Ошибка экспорта: %v", err))
		return "", err
	}
	a.log.Success("Конфигурация экспортирована (зашифровано)")
	return result, nil
}

// ImportConfig accepts both RESULTPROXY2: (password required) and the legacy
// RESULTPROXY: prefix (no password — surfaced with a warning).
//
//   - For v2 payloads: pass the user-supplied password. Wrong password
//     returns config.ErrWrongPassword.
//   - For legacy payloads: the first call returns config.ErrLegacyPlaintext
//     so the UI can warn the user that the source export was unencrypted.
//     The UI must re-call with allowLegacy=true once the user confirms.
func (a *App) ImportConfig(data, password string, allowLegacy bool) error {
	if a.config == nil {
		return fmt.Errorf("config manager not initialized")
	}
	imported, err := config.ImportConfig(data, password)
	if err != nil {
		if errors.Is(err, config.ErrLegacyPlaintext) {
			if !allowLegacy {
				// Bubble up so the UI can show the "unencrypted export" warning.
				return err
			}
			// User has acknowledged; fall through and apply.
		} else {
			a.log.Warning(fmt.Sprintf("Ошибка импорта: %v", err))
			return err
		}
	}
	existing := a.config.GetConfig()
	merged := config.MergeImport(existing, imported)
	if err := a.config.SaveConfig(merged); err != nil {
		return err
	}
	a.log.Success(fmt.Sprintf("Импортировано %d прокси", len(imported.Proxies)))
	wailsRuntime.EventsEmit(a.ctx, "config:updated", appConfigForUI(merged))
	return nil
}

func (a *App) GetPlatform() string {
	return runtime.GOOS
}

// PickAppForWhitelist opens a native file dialog so the user can choose an
// application to add to the per-app whitelist. The returned string is the
// canonical entry (basename of the executable on Windows/Linux, resolved
// CFBundleExecutable on macOS) ready to be appended to RoutingRules.AppWhitelist.
//
// Returns an empty string if the user cancels the dialog.
func (a *App) PickAppForWhitelist() (string, error) {
	if a.ctx == nil {
		return "", fmt.Errorf("app not started")
	}
	opts := wailsRuntime.OpenDialogOptions{
		Title: "Select application",
	}
	switch runtime.GOOS {
	case "windows":
		opts.Filters = []wailsRuntime.FileFilter{
			{DisplayName: "Executables (*.exe)", Pattern: "*.exe"},
		}
	case "darwin":
		// Cocoa's NSOpenPanel treats .app bundles as files by default, so the
		// user can pick "Brave.app" directly. Don't set a filter — it would
		// hide the bundles from the dialog.
		opts.DefaultDirectory = "/Applications"
	case "linux":
		opts.DefaultDirectory = "/usr/bin"
	}
	path, err := wailsRuntime.OpenFileDialog(a.ctx, opts)
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", nil
	}
	return system.NormalizeAppEntry(path), nil
}

func (a *App) IsAdmin() bool {
	return system.IsAdmin()
}

// RestartAsAdmin relaunches elevated. A non-empty connectProxyID makes the new
// instance connect to that server on its own; mode, when set, is applied first.
func (a *App) RestartAsAdmin(connectProxyID string, mode string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("getting executable path: %w", err)
	}

	err = system.RestartAsAdmin(exe, system.ElevationRelaunchArgs(connectProxyID, mode)...)
	if err == nil {
		recordExit("relaunch with administrator privileges")
		a.markQuitRequested()
		wailsRuntime.Quit(a.ctx)
	}
	return err
}

func (a *App) GetNetworkTraffic() system.TrafficStats {
	return system.GetNetworkTraffic()
}

func (a *App) GetNetworkStatus() system.NetworkStatus {
	if a.netmon == nil {
		return system.NetworkStatus{Online: true}
	}
	return a.netmon.GetStatus()
}

func (a *App) GetLANIPs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return []string{}
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, 4)
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			default:
				continue
			}
			ip4 := ip.To4()
			if ip4 == nil {
				continue
			}
			if ip4[0] == 127 {
				continue
			}
			if ip4[0] == 169 && ip4[1] == 254 {
				continue
			}
			s := ip4.String()
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func (a *App) SyncProxies(proxies []config.ProxyEntry) error {
	if a.startupReady != nil {
		select {
		case <-a.startupReady:
		default:
			return errors.New("config manager not initialized")
		}
	}
	if a.config == nil {
		return fmt.Errorf("config manager not initialized")
	}
	cfg := a.config.GetConfig()
	previousCount := len(cfg.Proxies)
	cfg.Proxies = proxies
	if err := a.config.SaveConfig(cfg); err != nil {
		return err
	}
	if a.log != nil && previousCount != len(proxies) {
		a.log.Info(fmt.Sprintf("[CONFIG] SyncProxies: профилей %d → %d", previousCount, len(proxies)))
	}
	a.refreshTrayProxyList()
	return nil
}

// DetectCountry resolves an IP to its ISO-3166 alpha-2 country code via the
// project-controlled GeoLite2 API. The previous implementation hit
// http://ip-api.com over plaintext HTTP, leaking the queried IP and being
// MITM-able. Failures yield "Unknown" so the UI can still render a row.
//
// The country is cached on disk (24h TTL) — a UI that renders flags for
// hundreds of subscription servers triggers at most one network call per
// unique IP per day.
func (a *App) DetectCountry(ip string) (string, error) {
	return a.detectCountry(ip, (*proxy.CountryClient).LookupCountryByIP)
}

// RedetectCountry asks the API again, skipping the 24h cache. Backs the
// refresh buttons, where the user expects a changed flag to show at once.
func (a *App) RedetectCountry(ip string) (string, error) {
	return a.detectCountry(ip, (*proxy.CountryClient).RefreshCountryByIP)
}

func (a *App) detectCountry(ip string, lookup func(*proxy.CountryClient, context.Context, string) (string, error)) (string, error) {
	cc := (*proxy.CountryClient)(nil)
	if a.smartProvider != nil {
		cc = a.smartProvider.Country
	}
	if cc == nil {
		// Fallback path: smart provider isn't initialised yet (e.g. before
		// engine boot). Build a one-off client; result still goes through
		// the project API, never third-party.
		cc = proxy.NewCountryClient(a.getUserDataPath())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	country, err := lookup(cc, ctx, ip)
	if err != nil {
		return "Unknown", err
	}
	return country, nil
}

func parseSubscriptionUserInfoHeader(v string) (upload, download, total, expire int64) {
	if v == "" {
		return 0, 0, 0, 0
	}
	for _, part := range strings.Split(v, ";") {
		part = strings.TrimSpace(part)
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.TrimSpace(strings.ToLower(kv[0]))
		val := strings.TrimSpace(kv[1])
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "upload":
			upload = n
		case "download":
			download = n
		case "total":
			total = n
		case "expire":
			expire = n
		}
	}
	return upload, download, total, expire
}

func parseSubscriptionHeaderText(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(v), "base64:") {
		raw := strings.TrimSpace(v[len("base64:"):])
		for _, enc := range [](*base64.Encoding){base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
			if decoded, err := enc.DecodeString(raw); err == nil {
				return strings.TrimSpace(string(decoded))
			}
		}
	}
	return v
}

func headerIsTruthy(h http.Header, key string) bool {
	v := strings.ToLower(strings.TrimSpace(h.Get(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func subscriptionEmptyBodyError(h http.Header) error {
	title := parseSubscriptionHeaderText(h.Get("Profile-Title"))
	announce := parseSubscriptionHeaderText(h.Get("Announce"))
	supportURL := subscriptionSupportURL("", h)
	hwidLimit := headerIsTruthy(h, "X-Hwid-Limit") || headerIsTruthy(h, "X-Hwid-Max-Devices-Reached")
	hwidNotSupported := headerIsTruthy(h, "X-Hwid-Not-Supported")

	reason := "подписка вернула пустой ответ"
	if hwidLimit {
		reason = "достигнут лимит устройств для подписки"
	} else if hwidNotSupported {
		reason = "провайдер требует передачу HWID"
	}

	details := make([]string, 0, 3)
	if title != "" {
		details = append(details, title)
	}
	if announce != "" {
		details = append(details, announce)
	}
	if supportURL != "" {
		details = append(details, "Поддержка: "+supportURL)
	}
	if len(details) == 0 {
		return errors.New(reason)
	}
	return fmt.Errorf("%s. %s", reason, strings.Join(details, " | "))
}

// subscriptionHWID returns the HWID header value for a subscription fetch.
// The raw machine-wide HWID is hashed together with the subscription host
// so the same device looks like a DIFFERENT id to provider A vs. provider B
// — removing the cross-correlation channel a hostile provider ecosystem
// could use to track users. Empty subURL (paste flow) falls back to the
// legacy machine-wide HWID so providers that rely on it for billing /
// device-limit still get a stable value within their own scope.
func (a *App) subscriptionHWID(subURL string) string {
	hwid, err := stableHWIDProvider(a.getUserDataPath())
	if err != nil {
		a.log.Warning(fmt.Sprintf("Не удалось получить HWID для запроса подписки: %v", err))
		return ""
	}
	hwid = strings.TrimSpace(hwid)
	if hwid == "" {
		return ""
	}
	host := subscriptionHostFromURL(subURL)
	if host == "" {
		return hwid
	}
	sum := sha256.Sum256([]byte(hwid + "|" + host + "|resultv-sub-hwid-v2"))
	return hex.EncodeToString(sum[:])
}

// subscriptionHostFromURL returns the lowercase host of a subscription URL,
// or "" if parsing fails. We strip the port so foo.com:8080 and foo.com:443
// share the same HWID (it's the same provider).
func subscriptionHostFromURL(subURL string) string {
	u, err := url.Parse(strings.TrimSpace(subURL))
	if err != nil || u == nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	return host
}

// subscriptionSupportHeaders lists the header names panels use for the
// provider's own address — a support page or the subscription's user page.
// Names are checked in this order; the first http(s) value wins.
var subscriptionSupportHeaders = []string{
	"Support-Url",
	"Subscription-Support-Url",
	"Support",
	"Profile-Web-Page-Url",
}

// subscriptionSupportURL picks the provider's support address out of the
// subscription answer. Nothing sent — nothing returned: the UI hides its
// support link rather than inventing one.
//
// Besides the known names, any header whose name mentions "support" is taken
// as long as its value is an http(s) URL. Panels differ in spelling, and a
// header we do not know by name still says plainly what it is.
func subscriptionSupportURL(subURL string, h http.Header) string {
	parsed, err := url.Parse(subURL)
	if err != nil {
		parsed = nil
	}
	absolute := func(v string) string {
		v = parseSubscriptionHeaderText(v)
		if v == "" {
			return ""
		}
		low := strings.ToLower(v)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			return v
		}
		// Providers also send bare hosts and site-relative paths.
		if strings.HasPrefix(v, "/") && parsed != nil && parsed.Scheme != "" && parsed.Host != "" {
			return parsed.Scheme + "://" + parsed.Host + v
		}
		if strings.HasPrefix(low, "t.me/") || strings.HasPrefix(low, "www.") {
			return "https://" + v
		}
		return ""
	}

	for _, key := range subscriptionSupportHeaders {
		if v := absolute(h.Get(key)); v != "" {
			return v
		}
	}
	for key, vals := range h {
		if len(vals) == 0 || !strings.Contains(strings.ToLower(key), "support") {
			continue
		}
		if v := absolute(vals[0]); v != "" {
			return v
		}
	}
	return ""
}

func subscriptionIconCandidates(subURL string, h http.Header) []string {
	parsed, err := url.Parse(subURL)
	if err != nil {
		parsed = nil
	}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		for _, x := range out {
			if x == s {
				return
			}
		}
		out = append(out, s)
	}
	for _, key := range []string{
		"Profile-Icon-Url",
		"Icon-Url",
		"Subscription-Icon",
		"Icon",
		"Profile-Icon",
	} {
		v := strings.TrimSpace(h.Get(key))
		if v == "" {
			continue
		}
		low := strings.ToLower(v)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			add(v)
			continue
		}
		if strings.HasPrefix(v, "/") && parsed != nil && parsed.Scheme != "" && parsed.Host != "" {
			add(parsed.Scheme + "://" + parsed.Host + v)
		}
	}
	for key, vals := range h {
		if len(vals) == 0 {
			continue
		}
		lk := strings.ToLower(key)
		if !strings.Contains(lk, "icon") {
			continue
		}
		v := strings.TrimSpace(vals[0])
		low := strings.ToLower(v)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			add(v)
		}
	}
	return out
}

func imageContentTypeFromBytes(buf []byte, headerCT string) string {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(headerCT, ";")[0]))
	if strings.HasPrefix(ct, "image/") {
		return ct
	}
	if ct == "application/vnd.microsoft.icon" || ct == "image/vnd.microsoft.icon" {
		return "image/x-icon"
	}
	if len(buf) >= 8 && buf[0] == 0x89 && buf[1] == 0x50 && buf[2] == 0x4e && buf[3] == 0x47 {
		return "image/png"
	}
	if len(buf) >= 4 && buf[0] == 0 && buf[1] == 0 && buf[2] == 1 && buf[3] == 0 {
		return "image/x-icon"
	}
	if len(buf) >= 2 && buf[0] == 0xff && buf[1] == 0xd8 {
		return "image/jpeg"
	}
	if len(buf) >= 6 {
		s6 := string(buf[0:6])
		if s6 == "GIF87a" || s6 == "GIF89a" {
			return "image/gif"
		}
	}
	if ct == "application/octet-stream" || ct == "binary/octet-stream" || ct == "" {
		if g := http.DetectContentType(buf); strings.HasPrefix(strings.ToLower(g), "image/") {
			return strings.ToLower(g)
		}
	}
	return ""
}

// isPrivateOrLoopback reports whether the given IP belongs to a range that
// the icon-fetch must not reach. We block loopback, link-local, multicast,
// unspecified, and all RFC1918 / unique-local v6 ranges. Without this an
// attacker-controlled subscription server could direct icon fetches at the
// user's LAN (router admin panels, internal services) and use response
// timings / sizes as an oracle.
func isPrivateOrLoopback(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsPrivate() {
		return true
	}
	// IsPrivate() handles 10/8, 172.16/12, 192.168/16, fc00::/7. Explicitly
	// also block CGNAT (100.64.0.0/10) and broadcast.
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && (v4[1]&0xC0) == 64 {
			return true
		}
		if v4.Equal(net.IPv4bcast) {
			return true
		}
	}
	return false
}

// safeImageDialer returns a net.Dialer whose Control hook blocks connections
// to private/loopback addresses. Using Control (instead of pre-resolving)
// closes the DNS-rebinding race where a hostile DNS returns a public IP to
// our LookupHost and a private IP to the actual dial.
func safeImageDialer() *net.Dialer {
	return &net.Dialer{
		Timeout: 6 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("icon fetch: bad address %q", address)
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("icon fetch: cannot parse %q", host)
			}
			if isPrivateOrLoopback(ip) {
				return fmt.Errorf("icon fetch: blocked private/loopback target %s", ip)
			}
			return nil
		},
	}
}

func inlineSmallImageFromURL(client *http.Client, imageURL string, referer string) string {
	if imageURL == "" {
		return ""
	}
	low := strings.ToLower(imageURL)
	// HTTPS-only: subscription icon URLs come from server-controlled headers
	// or HTML, so a hostile server could embed an http:// URL and observe
	// our request unencrypted. Refusing http here costs nothing — almost
	// every modern site serves icons over HTTPS.
	if !strings.HasPrefix(low, "https://") {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", subscriptionPageUserAgent)
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
	// Referer reveals the subscription URL (often containing a token) to
	// every third-party host that serves an icon. Only attach it when the
	// icon host matches the subscription host — that's the legitimate
	// "icon hosted by the provider" case.
	if rh := sameHostReferer(referer, imageURL); rh != "" {
		req.Header.Set("Referer", rh)
	}
	// Sandbox the connection through our SSRF-aware dialer. The default
	// client passed in shares the cookie jar but we override the transport.
	// DisableKeepAlives + CloseIdleConnections on return guarantees this
	// per-call Transport doesn't park idle sockets in a pool that nothing
	// will ever drain — icon fetches are one-shot and the Transport itself
	// is discarded after this function returns, so any kept-alive socket
	// would just dangle in the OS FD table until GC eventually finalised it.
	transport := &http.Transport{
		DialContext:           safeImageDialer().DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
		DisableKeepAlives:     true,
	}
	defer transport.CloseIdleConnections()
	safeClient := *client
	safeClient.Transport = transport
	resp, err := safeClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return ""
	}
	defer resp.Body.Close()
	const maxBytes = 262144
	buf, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || len(buf) > maxBytes {
		return ""
	}
	ct := imageContentTypeFromBytes(buf, resp.Header.Get("Content-Type"))
	if ct == "" {
		return ""
	}
	return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(buf)
}

func resolveSubscriptionIcon(client *http.Client, subURL string, h http.Header) string {
	cands := subscriptionIconCandidates(subURL, h)
	for _, cand := range cands {
		if data := inlineSmallImageFromURL(client, cand, subURL); data != "" {
			return data
		}
	}
	if len(cands) > 0 {
		return cands[0]
	}
	if fromPage := discoverIconFromSubscriptionPage(client, subURL); fromPage != "" {
		return fromPage
	}
	for _, cand := range originIconFallbackURLs(subURL) {
		if data := inlineSmallImageFromURL(client, cand, subURL); data != "" {
			return data
		}
	}
	return ""
}

func originIconFallbackURLs(subURL string) []string {
	parsed, err := url.Parse(subURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil
	}
	base := parsed.Scheme + "://" + parsed.Host
	return []string{
		base + "/assets/apple-touch-icon-180x180.png",
		base + "/assets/favicon-32x32.png",
		base + "/assets/favicon.ico",
		base + "/apple-touch-icon.png",
		base + "/apple-touch-icon-precomposed.png",
		base + "/favicon.ico",
	}
}

func pickIconFromSubscriptionHTML(client *http.Client, subURL string, html string) string {
	html = strings.TrimSpace(html)
	if html == "" {
		return ""
	}
	if len(html) > 262144 {
		html = html[:262144]
	}
	reMeta := regexp.MustCompile(`(?is)<meta[^>]+(?:property|name)=["'](?:og:image|twitter:image)["'][^>]+content=["']([^"']+)["']`)
	reMetaRev := regexp.MustCompile(`(?is)<meta[^>]+content=["']([^"']+)["'][^>]+(?:property|name)=["'](?:og:image|twitter:image)["']`)
	reApple1 := regexp.MustCompile(`(?is)<link[^>]+rel=["']apple-touch-icon["'][^>]+href=["']([^"']+)["']`)
	reApple2 := regexp.MustCompile(`(?is)<link[^>]+href=["']([^"']+)["'][^>]+rel=["']apple-touch-icon["']`)
	reLink := regexp.MustCompile(`(?is)<link[^>]+rel=["'][^"']*icon[^"']*["'][^>]+href=["']([^"']+)["']`)
	reLinkHrefFirst := regexp.MustCompile(`(?is)<link[^>]+href=["']([^"']+)["'][^>]+rel=["'][^"']*icon[^"']*["']`)
	reImgLogo := regexp.MustCompile(`(?is)<img[^>]+src=["']([^"']+)["'][^>]*(?:logo|brand)|(?:logo|brand)[^>]*<img[^>]+src=["']([^"']+)["']`)
	parsedBase, _ := url.Parse(subURL)
	resolve := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return ""
		}
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		if u.IsAbs() {
			return u.String()
		}
		if parsedBase == nil {
			return ""
		}
		return parsedBase.ResolveReference(u).String()
	}
	tryRegexes := func(re *regexp.Regexp) string {
		m := re.FindStringSubmatch(html)
		if len(m) == 0 {
			return ""
		}
		for i := 1; i < len(m); i++ {
			candidate := resolve(m[i])
			if candidate == "" {
				continue
			}
			if data := inlineSmallImageFromURL(client, candidate, subURL); data != "" {
				return data
			}
			continue
		}
		return ""
	}
	for _, re := range []*regexp.Regexp{reMeta, reMetaRev, reApple1, reApple2, reLink, reLinkHrefFirst, reImgLogo} {
		if got := tryRegexes(re); got != "" {
			return got
		}
	}
	return ""
}

func discoverIconFromSubscriptionPage(client *http.Client, subURL string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, subURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", subscriptionPageUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil || resp == nil {
		return ""
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 262144))
	if err != nil || len(body) == 0 {
		return ""
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	html := string(body)
	htmlOK := strings.Contains(ct, "text/html") || strings.Contains(ct, "html") || strings.Contains(ct, "xhtml")
	if !htmlOK && !strings.HasPrefix(strings.TrimSpace(html), "<") {
		return ""
	}
	return pickIconFromSubscriptionHTML(client, subURL, html)
}

// resolveEncryptedSubscriptionURL unwraps an RVSUB1-encrypted URL paste. Returns
// the decrypted URL when the input is encrypted; an empty string when the input
// is plaintext (caller keeps the original); an error when the payload decrypts
// to something that isn't a single http(s) URL.
func resolveEncryptedSubscriptionURL(input string) (string, error) {
	if !proxy.IsEncryptedSubscription(input) {
		return "", nil
	}
	plain, err := proxy.DecryptSubscription(input)
	if err != nil {
		return "", fmt.Errorf("decrypting subscription URL: %w", err)
	}
	plain = strings.TrimSpace(plain)
	if strings.ContainsAny(plain, "\r\n") {
		return "", fmt.Errorf("decrypted payload contains multiple lines — paste it in the content field, not the URL field")
	}
	lower := strings.ToLower(plain)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", fmt.Errorf("decrypted payload is not a URL — paste it in the content field instead")
	}
	return plain, nil
}

// impioSubscriptionHost is the impio panel host whose subscription endpoint
// historically required a "/json" path suffix. The panel later dropped the
// suffix (the raw URL now serves JSON directly and ".../json" answers HTTP
// 400), so neither form can be assumed. Var so tests can point it at a local
// server.
var impioSubscriptionHost = "my.impio.space"

// impioAlternateSubscriptionURL returns the impio URL with the "/json"
// suffix toggled — stripped when present, appended when absent — so the
// fetcher can retry the other form after a failure. Returns "" for
// non-impio or unparseable URLs (no alternate to try). This keeps both
// legacy stored ".../json" URLs and fresh raw URLs working regardless of
// which form the panel currently accepts.
func impioAlternateSubscriptionURL(subURL string) string {
	u, err := url.Parse(subURL)
	if err != nil || u.Host != impioSubscriptionHost {
		return ""
	}
	trimmed := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(trimmed, "/json") {
		u.Path = strings.TrimSuffix(trimmed, "/json")
	} else {
		u.Path = trimmed + "/json"
	}
	return u.String()
}

// ErrInsecureSubscription is returned by fetchSubscriptionFromURL when the
// URL uses plaintext http:// and the caller did not pass allowInsecure=true.
// The frontend dispatches on this string to show a "this subscription URL
// is unencrypted, continue anyway?" confirmation.
var ErrInsecureSubscription = errors.New("subscription URL uses plaintext HTTP — credentials and HWID would travel unencrypted")

// isInsecureSubURL reports whether subURL would expose the request over
// plaintext. Non-http(s) URLs (e.g. malformed input) are treated as
// insecure too — they'll fail downstream anyway, but the conservative
// answer avoids ever sending HWID to a non-https endpoint by mistake.
func isInsecureSubURL(subURL string) bool {
	low := strings.ToLower(strings.TrimSpace(subURL))
	return !strings.HasPrefix(low, "https://")
}

const officialSubscriptionDomain = "result-proxy.ru"

// isOfficialSubscriptionURL reports whether the subscription is ResultV's own:
// an https address on result-proxy.ru or one of its subdomains.
func isOfficialSubscriptionURL(subURL string) bool {
	u, err := url.Parse(strings.TrimSpace(subURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == officialSubscriptionDomain || strings.HasSuffix(host, "."+officialSubscriptionDomain)
}

// fetchSubscriptionFromURL fetches and parses a subscription. allowInsecure
// must be true to accept http:// URLs; when set, we also suppress the
// x-hwid header because sending a stable device identifier in plaintext is
// exactly the leak the warning is opted into.
// subscriptionFetch is everything one subscription answer carries: the servers
// themselves plus the metadata the provider ships alongside them in headers.
// It used to be ten positional return values, and every field the panels
// started sending made the next call site harder to read.
type subscriptionFetch struct {
	Entries      []config.ProxyEntry
	Upload       int64
	Download     int64
	Total        int64
	ExpireUnix   int64
	IconURL      string
	ProfileTitle string
	SupportURL   string
	RoutingLists []config.RoutingList
	Embedded     map[string]proxy.ParsedRoutingList
	Routing      subscriptionRoutingHeader
}

func (a *App) fetchSubscriptionFromURL(subURL string, allowInsecure bool) (subscriptionFetch, error) {
	return a.fetchSubscriptionFromURLWithOptions(subURL, allowInsecure, false)
}

func (a *App) fetchSubscriptionFromURLWithOptions(subURL string, allowInsecure bool, skipIcon bool) (subscriptionFetch, error) {
	if resolved, err := resolveEncryptedSubscriptionURL(subURL); err != nil {
		return subscriptionFetch{}, err
	} else if resolved != "" {
		subURL = resolved
	}
	insecure := isInsecureSubURL(subURL)
	if insecure && !allowInsecure {
		return subscriptionFetch{}, ErrInsecureSubscription
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Timeout: 15 * time.Second,
		Jar:     jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many subscription redirects")
			}
			if req.URL.Scheme != "https" && !allowInsecure {
				return ErrInsecureSubscription
			}
			original := via[0].URL
			if req.URL.Scheme != "https" || original.Scheme != req.URL.Scheme ||
				!strings.EqualFold(original.Host, req.URL.Host) {
				for _, header := range []string{"X-Hwid", "X-Device-Os", "X-Ver-Os", "X-Device-Model", "Referer"} {
					req.Header.Del(header)
				}
				req.Header.Set("User-Agent", "ResultV")
			}
			return nil
		},
	}
	metadata := a.subscriptionRequestMetadata()

	doFetch := func(userAgent string) (subscriptionFetch, bool, error) {
		var out subscriptionFetch
		req, err := http.NewRequest(http.MethodGet, subURL, nil)
		if err != nil {
			return out, false, fmt.Errorf("creating subscription request: %w", err)
		}
		req.Header.Set("User-Agent", userAgent)
		// Remnawave HWID device identification headers.
		req.Header.Set("x-device-os", metadata.Platform)
		req.Header.Set("x-ver-os", metadata.OSVersion)
		req.Header.Set("x-device-model", metadata.Model)
		// Only attach HWID to HTTPS requests. On plaintext http:// the HWID
		// would be sniffable end-to-end and would link the user's device
		// across every network hop and intermediary — the privacy cost
		// outweighs any HWID-based device-limit check the provider does.
		if !insecure && metadata.SendHWID {
			if hwid := a.subscriptionHWID(subURL); hwid != "" {
				req.Header.Set("x-hwid", hwid)
			}
		}

		resp, err := client.Do(req)
		if err != nil {
			return out, false, fmt.Errorf("fetching subscription: %w", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			return out, false, fmt.Errorf("subscription returned HTTP %d", resp.StatusCode)
		}

		out.ProfileTitle = parseSubscriptionHeaderText(resp.Header.Get("Profile-Title"))
		out.Upload, out.Download, out.Total, out.ExpireUnix = parseSubscriptionUserInfoHeader(resp.Header.Get("Subscription-Userinfo"))
		if !skipIcon {
			out.IconURL = resolveSubscriptionIcon(client, subURL, resp.Header)
		}
		out.SupportURL = subscriptionSupportURL(subURL, resp.Header)
		routingListsHeader := resp.Header.Get("Routing-Lists")
		if prof, off, rerr := proxy.ParseRoutingHeader(resp.Header.Get("Routing")); rerr != nil {
			a.log.Warning(fmt.Sprintf("Заголовок маршрутизации подписки не разобран: %v", rerr))
		} else {
			out.Routing = subscriptionRoutingHeader{Profile: prof, Off: off}
		}

		bodyBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			return out, false, fmt.Errorf("reading subscription body: %w", err)
		}
		bodyStr := string(bodyBytes)
		out.RoutingLists = proxy.ExtractSubscriptionRoutingLists(routingListsHeader, bodyStr)
		out.Embedded = proxy.ExtractEmbeddedRoutingLists(bodyStr)

		if !skipIcon && out.IconURL == "" && strings.Contains(bodyStr, "<link") {
			if fromBody := pickIconFromSubscriptionHTML(client, subURL, bodyStr); fromBody != "" {
				out.IconURL = fromBody
			}
		}

		trimmed := strings.TrimSpace(strings.TrimPrefix(bodyStr, "\uFEFF"))
		if trimmed == "" {
			return out, false, subscriptionEmptyBodyError(resp.Header)
		}

		isJSON := strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")

		out.Entries, err = proxy.ParseSubscriptionBody(bodyStr)
		if err != nil {
			return out, isJSON, err
		}

		return out, isJSON, nil
	}

	res, _, err := doFetch(metadata.UserAgent)
	if err != nil {
		// impio moved its subscription endpoint between ".../json" and the
		// raw path over time; retry the other form once before giving up.
		alt := impioAlternateSubscriptionURL(subURL)
		if alt == "" {
			return subscriptionFetch{}, err
		}
		subURL = alt
		var altErr error
		res, _, altErr = doFetch(metadata.UserAgent)
		if altErr != nil {
			// Report the original failure — it corresponds to the URL the
			// caller actually asked for.
			return subscriptionFetch{}, err
		}
	}

	entries := res.Entries
	providerName := extractProviderName(subURL)
	if res.ProfileTitle != "" {
		providerName = res.ProfileTitle
	}
	// Closely spaced imports can otherwise generate overlapping ranges of IDs.
	baseID := time.Now().UnixNano()
	for i := range entries {
		entries[i].SubscriptionURL = subURL
		entries[i].Provider = providerName
		entries[i].ID = fmt.Sprintf("%d", baseID+int64(i))
	}

	// Turn placeholder-host rows (e.g. 0.0.0.0) into SECTION labels; keep order.
	entries = proxy.FinalizeSubscriptionEntries(entries)

	autoCreated := false
	if groups, indv, splitOK := proxy.SplitAutoEntries(entries); splitOK && len(groups) > 0 {
		headByGroup := make(map[string]config.ProxyEntry, len(groups))
		memberGroup := make(map[string]string, len(entries)-len(indv))
		grouped := make([]config.ProxyEntry, 0, len(entries)-len(indv))
		for _, g := range groups {
			// Derived from the group name, not from its position: a provider
			// reordering its sections must not shuffle head IDs, which the
			// frontend uses for favourites and last-selected.
			autoID := fmt.Sprintf("%x", crc32.ChecksumIEEE([]byte(subURL+"auto:"+g.Name)))
			if proxy.IsRelayFailoverGroup(g) {
				for i := range g.Members {
					memberGroup[g.Members[i].ID] = g.Name
				}
				headByGroup[g.Name] = proxy.BuildRelayPairEntry(g, autoID, subURL, providerName)
				continue
			}

			// Rename auto members to "<flag> TYPE #N" labels. N restarts in
			// every group: the numbers are per-pool labels, and members are
			// hidden behind their head anyway.
			memberIDs := make([]string, len(g.Members))
			for i := range g.Members {
				flagEmoji, _ := proxy.StripLeadingFlagEmoji(g.Members[i].Name)
				typeName := strings.ToUpper(g.Members[i].Type)
				if flagEmoji != "" {
					g.Members[i].Name = fmt.Sprintf("%s %s #%d", flagEmoji, typeName, i+1)
				} else {
					g.Members[i].Name = fmt.Sprintf("%s #%d", typeName, i+1)
				}
				memberIDs[i] = g.Members[i].ID
				memberGroup[g.Members[i].ID] = g.Name
			}

			membersJSON, _ := json.Marshal(map[string]interface{}{"members": memberIDs})
			headByGroup[g.Name] = config.ProxyEntry{
				ID:              autoID,
				Name:            g.Name,
				Type:            "AUTO",
				Country:         proxy.CountryFromDisplayName(g.Name),
				SubscriptionURL: subURL,
				Provider:        providerName,
				Extra:           json.RawMessage(membersJSON),
			}
			grouped = append(grouped, g.Members...)
		}
		// Preserve the provider's original display order: emit each AUTO head
		// at the position of its first member alongside SECTION headers and
		// individual servers, followed by the hidden auto members at the tail.
		visible := make([]config.ProxyEntry, 0, len(groups)+len(indv))
		emittedHead := make(map[string]bool, len(groups))
		for _, e := range entries {
			if gName, isMember := memberGroup[e.ID]; isMember {
				if !emittedHead[gName] {
					visible = append(visible, headByGroup[gName])
					emittedHead[gName] = true
				}
				continue
			}
			visible = append(visible, e)
		}
		entries = make([]config.ProxyEntry, 0, len(visible)+len(grouped))
		entries = append(entries, visible...)
		entries = append(entries, grouped...)
		autoCreated = true
	}

	if !autoCreated {
		if sharedName, ok := proxy.ExtractAutoGroupName(entries); len(entries) > 1 && ok {
			memberIDs := make([]string, len(entries))
			for i := range entries {
				flagEmoji, _ := proxy.StripLeadingFlagEmoji(entries[i].Name)
				typeName := strings.ToUpper(entries[i].Type)
				if flagEmoji != "" {
					entries[i].Name = fmt.Sprintf("%s %s #%d", flagEmoji, typeName, i+1)
				} else {
					entries[i].Name = fmt.Sprintf("%s #%d", typeName, i+1)
				}
				memberIDs[i] = entries[i].ID
			}

			membersJSON, _ := json.Marshal(map[string]interface{}{"members": memberIDs})
			autoID := fmt.Sprintf("%x", crc32.ChecksumIEEE([]byte(subURL+"auto")))
			autoEntry := config.ProxyEntry{
				ID:              autoID,
				Name:            sharedName,
				Type:            "AUTO",
				Country:         proxy.CountryFromDisplayName(sharedName),
				SubscriptionURL: subURL,
				Provider:        providerName,
				Extra:           json.RawMessage(membersJSON),
			}
			entries = append([]config.ProxyEntry{autoEntry}, entries...)
			autoCreated = true
		}
	}
	// One counter for every shape: heads and individuals are visible, members
	// are not. The hand-rolled "1 + len(individualMembers)" assumed a single
	// AUTO head and silently undercounted as soon as there were two.
	visibleCount := visibleSubscriptionCount(entries)

	a.log.Success(fmt.Sprintf("Подписка загружена: %d серверов", visibleCount))
	res.Entries = entries
	return res, nil
}

// FetchSubscription performs a one-off subscription fetch (no persistence).
// allowInsecure must be true for plaintext http:// URLs — see
// ErrInsecureSubscription. The frontend should call this with false first
// and re-call with true only after surfacing the warning to the user.
func (a *App) FetchSubscription(subURL string, allowInsecure bool) (SubscriptionPreview, error) {
	res, err := a.fetchSubscriptionFromURLWithOptions(subURL, allowInsecure, true)
	return SubscriptionPreview{Proxies: res.Entries, RoutingLists: subscriptionRoutingDeclarations(res)}, err
}

// ParseSubscriptionText accepts pasted content. When the paste resolves to
// a URL (via RVSUB1 decryption), we still enforce https:// on the resolved
// target — there's no UI-side prompt for paste flows, so plaintext URLs are
// refused outright.
func (a *App) ParseSubscriptionText(text string) (SubscriptionPreview, error) {
	if proxy.IsDeepLink(text) {
		decoded, err := proxy.DecodeDeepLink(text)
		if err != nil {
			return SubscriptionPreview{}, err
		}
		text = decoded
	}
	text = strings.TrimSpace(text)
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		res, ferr := a.fetchSubscriptionFromURLWithOptions(text, false, true)
		return SubscriptionPreview{Proxies: res.Entries, RoutingLists: subscriptionRoutingDeclarations(res)}, ferr
	}
	if proxy.IsEncryptedSubscription(text) {
		if resolved, err := resolveEncryptedSubscriptionURL(text); err == nil && resolved != "" {
			res, ferr := a.fetchSubscriptionFromURLWithOptions(resolved, false, true)
			return SubscriptionPreview{Proxies: res.Entries, RoutingLists: subscriptionRoutingDeclarations(res)}, ferr
		}
	}
	entries, err := proxy.ParseSubscriptionBody(text)
	if err != nil {
		return SubscriptionPreview{}, err
	}
	lists := proxy.ExtractSubscriptionRoutingLists("", text)
	lists = append(lists, embeddedRoutingListDeclarations(proxy.ExtractEmbeddedRoutingLists(text))...)
	return SubscriptionPreview{
		Proxies:      proxy.FinalizeSubscriptionEntries(entries),
		RoutingLists: lists,
	}, nil
}

func (a *App) RefreshSubscription(subID string) ([]config.ProxyEntry, error) {
	if a.config == nil {
		return nil, fmt.Errorf("config manager not initialized")
	}

	cfg := a.config.GetConfig()
	var sub *config.Subscription
	for i := range cfg.Subscriptions {
		if cfg.Subscriptions[i].ID == subID {
			sub = &cfg.Subscriptions[i]
			break
		}
	}
	if sub == nil {
		return nil, fmt.Errorf("subscription %s not found", subID)
	}

	// Replay the consent the user gave when adding this subscription. If
	// they accepted plaintext at AddSubscription time, refresh keeps using
	// http; if not, an http URL refresh will fail with ErrInsecureSubscription
	// and the UI must re-prompt before retrying.
	// Skip re-downloading the subscription icon when we already have an inlined
	// data URL stored: avoids an extra network roundtrip (and potential timeout)
	// on every refresh.
	skipIcon := strings.HasPrefix(strings.TrimSpace(sub.IconURL), "data:image/")
	res, err := a.fetchSubscriptionFromURLWithOptions(sub.URL, sub.AllowInsecure, skipIcon)
	if err != nil {
		return nil, fmt.Errorf("refreshing subscription %s: %w", sub.Name, err)
	}
	entries := res.Entries

	// A hand-picked name wins over the profile title: the user renamed this
	// subscription precisely because the provider's own title was not what
	// they wanted to see in the list.
	official := isOfficialSubscriptionURL(sub.URL)
	displayName := sub.Name
	if res.ProfileTitle != "" && (official || !sub.NameOverridden) {
		displayName = res.ProfileTitle
	}
	for i := range entries {
		entries[i].Provider = displayName
		entries[i].SubscriptionURL = sub.URL
	}

	for i := range cfg.Subscriptions {
		if cfg.Subscriptions[i].ID == subID {
			cfg.Subscriptions[i].UpdatedAt = time.Now().Format(time.RFC3339)
			cfg.Subscriptions[i].TrafficUpload = res.Upload
			cfg.Subscriptions[i].TrafficDownload = res.Download
			cfg.Subscriptions[i].TrafficTotal = res.Total
			cfg.Subscriptions[i].ExpireUnix = res.ExpireUnix
			if res.ProfileTitle != "" && (official || !cfg.Subscriptions[i].NameOverridden) {
				cfg.Subscriptions[i].Name = res.ProfileTitle
			}
			if res.IconURL != "" {
				cfg.Subscriptions[i].IconURL = res.IconURL
			}
			// Адрес поддержки может и появиться, и пропасть: провайдер волен
			// убрать заголовок, и тогда тег в окне настроек должен исчезнуть.
			cfg.Subscriptions[i].SupportURL = res.SupportURL
			break
		}
	}
	if err := a.config.SaveConfig(cfg); err != nil {
		a.log.Error(fmt.Sprintf("Ошибка сохранения после обновления подписки: %v", err))
	}
	if err := a.syncSubscriptionRoutingProfile(subID, subscriptionRoutingDeclarations(res), nil, res.Embedded, res.Routing, false); err != nil {
		a.log.Warning(fmt.Sprintf("Ошибка синхронизации списков маршрутизации подписки: %v", err))
	}

	visibleCount := len(entries)
	memberIDs := make(map[string]bool)
	for _, e := range entries {
		if e.Type == "AUTO" {
			var extra map[string]interface{}
			if err := json.Unmarshal(e.Extra, &extra); err == nil {
				if mems, ok := extra["members"].([]interface{}); ok {
					for _, m := range mems {
						if ms, ok := m.(string); ok {
							memberIDs[ms] = true
						}
					}
				}
			}
		}
	}
	visibleCount = 0
	for _, e := range entries {
		if !memberIDs[e.ID] {
			visibleCount++
		}
	}

	a.log.Success(fmt.Sprintf("Подписка '%s' обновлена: %d серверов", displayName, visibleCount))
	a.warmupAutoGroupAsync("")
	return entries, nil
}

// AddSubscription stores a new subscription. allowInsecure=true must be
// passed explicitly for http:// URLs after the user has confirmed the
// warning. The consent is persisted on the Subscription record so
// RefreshSubscription doesn't need to re-prompt.
func (a *App) AddSubscription(name, subURL string, allowInsecure bool, source string, disabledListURLs []string) ([]config.ProxyEntry, error) {
	return a.addSubscription(name, subURL, allowInsecure, source, disabledListURLs, false)
}

func (a *App) addSubscription(name, subURL string, allowInsecure bool, source string, disabledListURLs []string, installProxies bool) ([]config.ProxyEntry, error) {
	if a.config == nil {
		return nil, fmt.Errorf("config manager not initialized")
	}

	cfg := a.config.GetConfig()
	staleIdx := -1
	for i, s := range cfg.Subscriptions {
		if installProxies || s.URL != subURL {
			continue
		}
		hasProxies := false
		for _, p := range cfg.Proxies {
			if p.SubscriptionURL == subURL {
				hasProxies = true
				break
			}
		}
		if hasProxies {
			return nil, fmt.Errorf("подписка с этим URL уже добавлена")
		}
		// Subscription record is orphaned (proxies were deleted but the
		// subscription metadata stayed). Drop it so the new import can take
		// its place.
		staleIdx = i
		break
	}
	if staleIdx >= 0 {
		staleSubID := cfg.Subscriptions[staleIdx].ID
		cfg.Subscriptions = append(cfg.Subscriptions[:staleIdx], cfg.Subscriptions[staleIdx+1:]...)
		a.removeSubscriptionRoutingLists(&cfg, staleSubID)
		if err := a.config.SaveConfig(cfg); err != nil {
			return nil, fmt.Errorf("clearing stale subscription: %w", err)
		}
	}

	res, err := a.fetchSubscriptionFromURL(subURL, allowInsecure)
	if err != nil {
		return nil, err
	}
	entries := res.Entries
	displayName := name
	if res.ProfileTitle != "" {
		displayName = res.ProfileTitle
	}

	sub := config.Subscription{
		ID:              fmt.Sprintf("%d", time.Now().UnixNano()),
		Name:            displayName,
		URL:             subURL,
		UpdatedAt:       time.Now().Format(time.RFC3339),
		TrafficUpload:   res.Upload,
		TrafficDownload: res.Download,
		TrafficTotal:    res.Total,
		ExpireUnix:      res.ExpireUnix,
		IconURL:         res.IconURL,
		SupportURL:      res.SupportURL,
		Source:          strings.TrimSpace(source),
		// Only mark as allow-insecure when the URL actually is plaintext —
		// no need to flag https:// subscriptions, which would be misleading.
		AllowInsecure: allowInsecure && isInsecureSubURL(subURL),
	}

	for i := range entries {
		entries[i].Provider = displayName
	}

	if installProxies {
		stored, added, err := a.config.AddSubscriptionWithProxies(sub, entries)
		if err != nil {
			return nil, fmt.Errorf("saving subscription: %w", err)
		}
		if !added {
			return entries, nil
		}
		sub = stored
	} else {
		cfg.Subscriptions = append(cfg.Subscriptions, sub)
		if err := a.config.SaveConfig(cfg); err != nil {
			return nil, fmt.Errorf("saving subscription: %w", err)
		}
	}
	// The user answered the routing question in the import dialog just now, so
	// what they accepted takes effect immediately rather than on some later
	// connect.
	if err := a.syncSubscriptionRoutingProfile(sub.ID, subscriptionRoutingDeclarations(res), disabledListURLs, res.Embedded, res.Routing, !installProxies); err != nil {
		a.log.Warning(fmt.Sprintf("[ROUTING] Не удалось применить списки подписки %q: %v", displayName, err))
	}

	visibleCount := len(entries)
	memberIDs := make(map[string]bool)
	for _, e := range entries {
		if e.Type == "AUTO" {
			var extra map[string]interface{}
			if err := json.Unmarshal(e.Extra, &extra); err == nil {
				if mems, ok := extra["members"].([]interface{}); ok {
					for _, m := range mems {
						if ms, ok := m.(string); ok {
							memberIDs[ms] = true
						}
					}
				}
			}
		}
	}
	visibleCount = 0
	for _, e := range entries {
		if !memberIDs[e.ID] {
			visibleCount++
		}
	}

	a.log.Success(fmt.Sprintf("Подписка '%s' добавлена: %d серверов", displayName, visibleCount))
	return entries, nil
}

// UpdateSubscription stores the per-subscription settings the servers page
// offers: display name, whether its servers show up on the home screen, and
// its own auto-refresh interval.
//
// updateIntervalMinutes is the interval in minutes; 0 means "never refresh on
// a timer" and a negative value means "follow the global setting".
//
// The name is also written onto every entry of this subscription: Provider is
// what the tray menu and the "sort by provider" order read, and leaving the
// old title there would show two different names for one subscription.
func (a *App) UpdateSubscription(subID, name string, showOnHome bool, updateIntervalMinutes int) error {
	if a.config == nil {
		return fmt.Errorf("config manager not initialized")
	}

	cfg := a.config.GetConfig()
	idx := -1
	for i := range cfg.Subscriptions {
		if cfg.Subscriptions[i].ID == subID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("subscription %s not found", subID)
	}

	sub := &cfg.Subscriptions[idx]
	trimmed := strings.TrimSpace(name)
	if trimmed != "" && trimmed != sub.Name && !isOfficialSubscriptionURL(sub.URL) {
		sub.Name = trimmed
		sub.NameOverridden = true
		for i := range cfg.Proxies {
			if cfg.Proxies[i].SubscriptionURL == sub.URL {
				cfg.Proxies[i].Provider = trimmed
			}
		}
	}

	show := showOnHome
	sub.ShowOnHome = &show

	if updateIntervalMinutes < 0 {
		sub.UpdateIntervalMinutes = nil
	} else {
		minutes := updateIntervalMinutes
		sub.UpdateIntervalMinutes = &minutes
	}

	if err := a.config.SaveConfig(cfg); err != nil {
		return err
	}
	a.refreshTrayProxyList()
	return nil
}

func (a *App) DeleteSubscription(subID string) error {
	if a.config == nil {
		return fmt.Errorf("config manager not initialized")
	}

	cfg := a.config.GetConfig()
	found := false
	subURL := ""
	newSubs := make([]config.Subscription, 0, len(cfg.Subscriptions))
	for _, s := range cfg.Subscriptions {
		if s.ID == subID {
			found = true
			subURL = s.URL
			continue
		}
		newSubs = append(newSubs, s)
	}
	if !found {
		return fmt.Errorf("subscription %s not found", subID)
	}
	cfg.Subscriptions = newSubs
	// Серверы подписки уходят вместе с ней, и уходят здесь: раньше их вычищал
	// только фронт своим списком, а на диск это попадало отдельным SyncProxies.
	// Стоило ему не доехать — на странице оставалась подписка без серверов либо
	// серверы без подписки. Удаление должно быть одним сохранением.
	//
	// Свежий слайс обязателен: GetConfig отдаёт слайсы, алиасящие живой кэш.
	if subURL != "" {
		kept := make([]config.ProxyEntry, 0, len(cfg.Proxies))
		for _, p := range cfg.Proxies {
			if p.SubscriptionURL == subURL {
				continue
			}
			kept = append(kept, p)
		}
		cfg.Proxies = kept
	}
	a.removeSubscriptionRoutingLists(&cfg, subID)
	defer func() {
		if err := a.removeSubscriptionRoutingProfile(subID); err != nil {
			a.log.Warning(fmt.Sprintf("Не удалось убрать профиль маршрутизации подписки: %v", err))
		}
	}()
	if err := a.config.SaveConfig(cfg); err != nil {
		return err
	}
	a.syncRoutingListSpecs()
	a.refreshTrayProxyList()
	return nil
}

// visibleSubscriptionCount returns the number of entries the user actually
// sees in the list view: every entry minus the ones hidden behind an AUTO
// group as members.
func visibleSubscriptionCount(entries []config.ProxyEntry) int {
	memberIDs := subscriptionAutoMemberIDs(entries)
	visible := 0
	for _, e := range entries {
		if !memberIDs[e.ID] {
			visible++
		}
	}
	return visible
}

func subscriptionAutoMemberIDs(entries []config.ProxyEntry) map[string]bool {
	memberIDs := make(map[string]bool)
	for _, e := range entries {
		if !strings.EqualFold(e.Type, "AUTO") || len(e.Extra) == 0 {
			continue
		}
		var extra map[string]interface{}
		if err := json.Unmarshal(e.Extra, &extra); err != nil {
			continue
		}
		mems, _ := extra["members"].([]interface{})
		for _, m := range mems {
			if ms, ok := m.(string); ok {
				memberIDs[ms] = true
			}
		}
	}
	return memberIDs
}

func extractProviderName(subURL string) string {
	u, err := url.Parse(subURL)
	if err != nil || u.Host == "" {
		return "Subscription"
	}
	host := u.Hostname()

	host = strings.TrimPrefix(host, "www.")

	parts := strings.Split(host, ".")
	if len(parts) >= 2 {
		name := parts[len(parts)-2]

		if len(name) > 0 {
			return strings.ToUpper(name[:1]) + name[1:]
		}
	}
	return host
}

func (a *App) getUserDataPath() string {
	return system.UserDataDir()
}

func (a *App) getAppRootDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

// Wails answers SIGTERM/SIGINT with a window close, which BeforeClose turns
// into hide-to-tray: the process ignored `kill` and logout.
func (a *App) quitOnTermination() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(ch)
	select {
	case sig := <-ch:
		recordExit("received signal " + sig.String())
		a.markQuitRequested()
		wailsRuntime.Quit(a.ctx)
	case <-a.ctx.Done():
	}
}

func (a *App) markQuitRequested() {
	a.stateMu.Lock()
	a.quitRequested = true
	a.stateMu.Unlock()
	// Release the single-instance lock the moment we commit to quitting (tray
	// "Выход", or the elevation restart for tunnel mode). Otherwise the
	// successor process — the elevated copy, or a user relaunch during our slow
	// shutdown — finds the mutex still held, bounces itself as a "second
	// instance" and exits with no window. Freeing it here lets that process
	// acquire the lock and show a real window.
	system.ReleaseSingletonLock()
}

func (a *App) restoreMainWindow() {
	if a.ctx == nil {
		return
	}
	// If we're already quitting, the window is being torn down on purpose. A
	// late activation (e.g. a second instance pinging us mid-shutdown) must not
	// fight that teardown — and must not reach verifyWindowOrExit, whose
	// os.Exit(0) would abort the in-flight network cleanup in shutdown() and
	// strand the system proxy / DNS / tun.
	a.stateMu.Lock()
	quitting := a.quitRequested
	a.stateMu.Unlock()
	if quitting {
		return
	}
	a.trayHidden.Store(0)
	if runtime.GOOS == "darwin" {
		wailsRuntime.Show(a.ctx)
	}
	wailsRuntime.WindowUnminimise(a.ctx)
	wailsRuntime.WindowShow(a.ctx)

	wailsRuntime.WindowSetAlwaysOnTop(a.ctx, true)
	wailsRuntime.WindowSetAlwaysOnTop(a.ctx, false)

	go a.verifyWindowOrExit()
}

// verifyWindowOrExit checks that the main window became visible after a restore
// attempt. If WebView2 has crashed (common after system sleep/suspend), the
// window will never appear even though the process is still alive. In that case
// we exit so the user can relaunch cleanly — the singleton mutex releases on
// exit, unblocking the new instance.
func (a *App) verifyWindowOrExit() {
	time.Sleep(1200 * time.Millisecond)
	if !system.IsMainWindowVisible() {
		a.log.Warning("Окно не стало видимым после восстановления — возможно WebView2 завис. Перезапустите приложение.")
		dumpAllGoroutines("window-hang")
		recordExit("window did not become visible")
		os.Exit(0)
	}
}

func (a *App) refreshTrayProxyList() {
	if a.tray == nil || a.config == nil {
		return
	}
	cfg := a.config.GetConfig()
	selectedID := cfg.Settings.LastSelectedProxyID
	status := a.GetStatus()
	if status.IsConnected && status.CurrentProxy != nil {
		a.tray.SetConnectedProxy(a.resolveProxyID(*status.CurrentProxy), fmt.Sprintf("%s:%d", status.CurrentProxy.IP, status.CurrentProxy.Port))
		a.setWindowTitleConnected(*status.CurrentProxy)
	} else {
		a.tray.SetDisconnected()
		a.setWindowTitleDisconnected()
	}
	a.logTrayProxyAnomalies(cfg.Proxies)
	a.tray.UpdateServerList(buildTrayServerList(cfg), selectedID)
}

// logTrayProxyAnomalies logs the two failure modes responsible for "click X,
// connect to Y":
//
//  1. Duplicate IDs in cfg.Proxies — connectFromTray's linear lookup picks
//     the FIRST match, so the visually different second entry routes to the
//     first one's IP.
//  2. AUTO.Extra.members listing IDs that don't exist in cfg.Proxies
//     ("orphan members") — filter does not hide them because there's
//     nothing to hide, but they're also unreachable from ResolveAutoCandidates.
//
// Both anomalies are silent corruption that the user can only detect by
// observing wrong-server behaviour; logging them here puts a breadcrumb in
// the log so support can immediately tell what's wrong with a saved config.
func (a *App) logTrayProxyAnomalies(proxies []config.ProxyEntry) {
	// ID duplicate detection.
	idCounts := make(map[string]int, len(proxies))
	for _, p := range proxies {
		if p.ID == "" {
			continue
		}
		idCounts[p.ID]++
	}
	for id, n := range idCounts {
		if n > 1 && a.log != nil {
			var names []string
			for _, p := range proxies {
				if p.ID == id {
					name := strings.TrimSpace(p.Name)
					if name == "" {
						name = fmt.Sprintf("%s:%d", p.IP, p.Port)
					}
					names = append(names, name)
				}
			}
			a.log.Warning(fmt.Sprintf("[TRAY] коллизия ID=%s между %d прокси: %s — выбор из трея может попасть не на тот сервер. Удалите дубликаты.",
				id, n, strings.Join(names, " / ")))
		}
	}
	// Orphan AUTO members detection.
	existingIDs := make(map[string]struct{}, len(proxies))
	for _, p := range proxies {
		if p.ID != "" {
			existingIDs[p.ID] = struct{}{}
		}
	}
	for _, p := range proxies {
		if !strings.EqualFold(p.Type, "AUTO") || len(p.Extra) == 0 {
			continue
		}
		var parsed struct {
			Members []string `json:"members"`
		}
		if p.Extra[0] == '"' {
			var s string
			if err := json.Unmarshal(p.Extra, &s); err == nil {
				_ = json.Unmarshal([]byte(s), &parsed)
			}
		} else {
			_ = json.Unmarshal(p.Extra, &parsed)
		}
		orphans := 0
		for _, mid := range parsed.Members {
			if mid == "" {
				continue
			}
			if _, ok := existingIDs[mid]; !ok {
				orphans++
			}
		}
		if orphans > 0 && a.log != nil {
			autoLabel := strings.TrimSpace(p.Name)
			if autoLabel == "" {
				autoLabel = p.ID
			}
			a.log.Warning(fmt.Sprintf("[TRAY] AUTO «%s» ссылается на %d несуществующих узлов из %d — обновите подписку, иначе клик по AUTO попадёт не туда",
				autoLabel, orphans, len(parsed.Members)))
		}
	}
}

func (a *App) setLastSelectedProxy(proxyID string) error {
	if proxyID == "" || a.config == nil {
		return nil
	}
	cfg := a.config.GetConfig()
	if cfg.Settings.LastSelectedProxyID == proxyID {
		return nil
	}
	cfg.Settings.LastSelectedProxyID = proxyID
	if err := a.config.SaveConfig(cfg); err != nil {
		return err
	}
	a.refreshTrayProxyList()
	a.warmupAutoGroupAsync(proxyID)
	return nil
}

// proxyLogLabel names a proxy entry for the log without exposing a
// subscription provider's backend address.
//
// A provider's node domains and IPs are theirs, not ours to publish: the log
// is user-visible and exportable, so one shared log hands out the whole
// backend list. internal/proxy has enforced this from the start — every
// address it prints sits behind `SubscriptionURL == ""` (manager.Connect,
// BuildTunnelModeConfig's readiness line) and newSingBoxLogWriter scrubs the
// server out of engine output — but app.go's AUTO paths printed member
// host:port directly. This is the missing guard, in one place so the next
// caller inherits it.
//
// Manual entries keep "name (host:port)": the user owns that server, already
// sees the address in the UI, and there the address IS the diagnostic.
func proxyLogLabel(p config.ProxyEntry) string {
	name := strings.TrimSpace(p.Name)
	country := strings.ToUpper(strings.TrimSpace(p.Country))
	addr := strings.TrimSpace(p.IP)

	if strings.TrimSpace(p.SubscriptionURL) == "" && addr != "" {
		if name != "" {
			return fmt.Sprintf("«%s» (%s:%d)", name, addr, p.Port)
		}
		return fmt.Sprintf("%s:%d", addr, p.Port)
	}

	switch {
	case name != "" && country != "":
		return fmt.Sprintf("«%s» (%s)", name, country)
	case name != "":
		return fmt.Sprintf("«%s»", name)
	case country != "":
		return fmt.Sprintf("узел (%s)", country)
	default:
		// Nothing safe left to say. Naming the node at all beats falling back
		// to the address, which is the one thing that must not appear.
		return "узел подписки"
	}
}

// formatAutoPickLine reports which member an AUTO group resolved to. It is the
// single surviving AUTO diagnostic: the per-member probe table that used to
// accompany it listed every node's host:port and RTT, which meant a routine
// tray click dumped the provider's entire backend list into the log.
func formatAutoPickLine(autoLabel string, count int, pick config.ProxyEntry) string {
	return fmt.Sprintf("[PROXY] AUTO «%s»: кандидатов %d, первый — %s",
		strings.TrimSpace(autoLabel), count, proxyLogLabel(pick))
}

// formatAutoSweepTimingLine reports how long the ranking took. Counts and
// milliseconds only: this line lands in a log the user can export, so it must
// never name a node. See proxyLogLabel for the same rule on the pick line.
func formatAutoSweepTimingLine(groupName string, probed int, diag proxy.AutoProbeDiagnostics) string {
	if diag.FromCache {
		return fmt.Sprintf("[PROXY] AUTO «%s»: результат из кэша (%d узлов), опрос не потребовался",
			strings.TrimSpace(groupName), probed)
	}
	// "фаза 2 0ms" would read two ways — instantaneous, or never started (phase
	// 1 found nobody to shortlist). An empty Phase2 tells the two apart, so say
	// which one it is instead of leaving the reader to guess from a plausible
	// but impossible zero.
	phase2 := fmt.Sprintf("%dms", diag.Phase2Dur.Milliseconds())
	if len(diag.Phase2) == 0 {
		phase2 = "не запускалась"
	}
	// Survivor counts, not just durations. When AUTO misbehaves the one thing
	// a log reader needs is which phase lost the nodes — the 2026-09-05 report
	// had to be reconstructed from node_stats.json timestamps because these
	// two numbers were not written down anywhere. Counts and milliseconds
	// only: this line lands in an exportable log, so no node may be named.
	line := fmt.Sprintf("[PROXY] AUTO «%s»: опрошено %d узлов — фаза 1 %dms (живых %d), фаза 2 %s (прошли %d)",
		strings.TrimSpace(groupName), probed,
		diag.Phase1Dur.Milliseconds(), countProbeOK(diag.Phase1),
		phase2, countProbeOK(diag.Phase2))
	if diag.DegradedToPhase1 {
		line += " — фаза 2 не подтвердила ни одного узла, выбор сделан по фазе 1"
		if reasons := summarizeProbeFailures(diag.Phase2); reasons != "" {
			line += " [" + reasons + "]"
		}
	}
	return line
}

// countProbeOK counts the rows a probe phase marked reachable.
func countProbeOK(rows []proxy.AutoProbeResult) int {
	n := 0
	for _, r := range rows {
		if r.OK {
			n++
		}
	}
	return n
}

// summarizeProbeFailures renders a phase's failure reasons as "stage/reason×N",
// ordered so the log line is identical for identical input. The vocabulary is
// the fixed one sanitizeStatReason enforces (timeout, connection_refused, …),
// never an interpolated address — that is what makes it safe to print here.
func summarizeProbeFailures(rows []proxy.AutoProbeResult) string {
	counts := map[string]int{}
	for _, r := range rows {
		if r.OK {
			continue
		}
		reason := strings.TrimSpace(r.Reason)
		if reason == "" {
			reason = "неизвестно"
		}
		stage := strings.TrimSpace(r.Stage)
		if stage == "" {
			stage = "?"
		}
		counts[stage+"/"+reason]++
	}
	if len(counts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s×%d", k, counts[k]))
	}
	return strings.Join(parts, ", ")
}

// extractAutoMembers reads the member ID list out of an AUTO head's Extra.
// Providers' Extra reaches us in two shapes — raw JSON object, or that object
// encoded as a JSON string — so both are handled.
func extractAutoMembers(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var parsed struct {
		Members []string `json:"members"`
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			_ = json.Unmarshal([]byte(s), &parsed)
		}
	} else {
		_ = json.Unmarshal(raw, &parsed)
	}
	return parsed.Members
}

// getLastAutoNodeKey reads lastAutoNodeKey under RLock. See the field comment
// on App.lastAutoNodeKeyMu for why this can't be a bare field read: tray
// clicks run concurrently, one goroutine's read here can race another's write
// in setLastAutoNodeKey.
func (a *App) getLastAutoNodeKey() string {
	a.lastAutoNodeKeyMu.RLock()
	defer a.lastAutoNodeKeyMu.RUnlock()
	return a.lastAutoNodeKey
}

// setLastAutoNodeKey writes lastAutoNodeKey under Lock. See getLastAutoNodeKey.
func (a *App) setLastAutoNodeKey(key string) {
	a.lastAutoNodeKeyMu.Lock()
	defer a.lastAutoNodeKeyMu.Unlock()
	a.lastAutoNodeKey = key
}

// autoOutcomeKey returns the AutoNodeKey to record a connect outcome under
// for the index-th candidate connectFromTray just tried on proxyID, or "" if
// nothing should be recorded.
//
// Two guards, both mirroring ReportAutoConnectOutcome (the frontend's
// equivalent path):
//
//   - isAuto: a plain (non-AUTO) server has nothing in a.autoCandidates and
//     no AUTO cache to fold a result into — the frontend's retry loop
//     deliberately skips reportAutoConnectOutcome with the same `if (isAuto)`
//     guard (useDaemonControl.js). Without it, connecting to a plain server
//     from the tray would overwrite the global lastAutoNodeKey with a key no
//     AUTO group's cache contains (every AUTO row would then revert to
//     showing the member minimum) and write a junk entry to node_stats.json.
//
//   - the key comes from a.autoCandidates[proxyID][index] — the UNSTAMPED
//     entry RankAutoCandidates produced and ResolveAutoCandidates cached —
//     not from AutoNodeKey(candidate) computed on the identity-stamped copy
//     connectFromTray actually dials. ResolveAutoCandidates overwrites a
//     blank member SubscriptionURL with the head's before returning
//     candidates, and AutoNodeKey hashes SubscriptionURL, so stamping can
//     change the key. Hashing the stamped copy would then produce a key
//     ReportAutoConnectOutcome (which always reads the cache) could never
//     reproduce, splitting one node's history across two keys.
func (a *App) autoOutcomeKey(proxyID string, isAuto bool, index int) string {
	if !isAuto {
		return ""
	}
	a.autoCandidatesMu.Lock()
	cached := a.autoCandidates[proxyID]
	a.autoCandidatesMu.Unlock()
	if index < 0 || index >= len(cached) {
		return ""
	}
	return proxy.AutoNodeKey(cached[index])
}

// ReportAutoConnectOutcome lets the UI retry loop feed real connection results
// into node statistics. The UI connects by candidate address, so the backend
// cannot observe which candidate was tried without being told.
//
// The key is NOT rebuilt from ip/port. AutoNodeKey hashes Username, Password
// and Extra as well as the address, so a key reconstructed from the address
// alone would never match the one the probe recorded, and the two halves of
// a node's history would accumulate under different keys while appearing to
// work. Instead the candidate is looked up by candidateIndex in the list
// ResolveAutoCandidates cached for this proxyID and keyed off the full entry.
//
// candidateIndex is the position the UI iterated to (its retry loop's `i`),
// not a value derived from the address: CDN-fronted and multi-account panels
// can issue several distinct members sharing one host:port:type
// (AutoNodeKey's doc comment), so an address alone does not identify a
// unique candidate. ip/port are still required and checked against the
// cached entry at that index — if the cache was replaced since the UI got
// its list (e.g. a subscription refresh ran ResolveAutoCandidates again),
// the index could now point at a different node. Misattributing a result to
// the wrong node is worse than losing a datapoint, so any mismatch or
// out-of-range index is a silent no-op.
//
// No reason is accepted from the UI: res.message is user-facing text that can
// contain a host:port, and node_stats.json is unencrypted. Failures are
// recorded as the canned "error".
func (a *App) ReportAutoConnectOutcome(proxyID string, candidateIndex int, ip string, port int, ok bool) {
	a.autoCandidatesMu.Lock()
	cached := a.autoCandidates[proxyID]
	a.autoCandidatesMu.Unlock()

	if candidateIndex < 0 || candidateIndex >= len(cached) {
		return
	}
	c := cached[candidateIndex]
	if c.IP != ip || c.Port != port {
		return
	}
	key := proxy.AutoNodeKey(c)
	if ok {
		proxy.RecordConnectOutcome(key, true, "")
		a.setLastAutoNodeKey(key)
	} else {
		proxy.RecordConnectOutcome(key, false, "error")
	}
}

// AutoGroupStatus reports which member an AUTO group currently resolves to and
// its measured RTT, so the UI can show the node actually in use instead of the
// group minimum — one unusually fast member used to set the number for the
// whole group.
type AutoGroupStatus struct {
	NodeName string `json:"nodeName"`
	NodeIP   string `json:"nodeIp"`
	RTTms    int64  `json:"rttMs"`
	Known    bool   `json:"known"`
}

// GetAutoGroupStatus reports the node that proxyID's AUTO group currently
// resolves to (per the last successful connect) and its measured RTT.
//
// lastAutoNodeKey is a single global value, not scoped to one group: with more
// than one AUTO group configured, matching it without checking group
// membership would make every group's row echo whichever group connected
// last. Restricting the search to a.autoCandidates[proxyID] — the member list
// ResolveAutoCandidates cached for THIS group — keeps a match scoped to nodes
// that actually belong to it.
//
// NodeName/NodeIP are read from that cache rather than stored in dedicated
// App fields: both call sites that set lastAutoNodeKey (ReportAutoConnectOutcome,
// connectFromTray) already hold the full config.ProxyEntry they keyed off, and
// the cache holds that same entry, so there is nothing else to keep in sync.
//
// EWMARTTms can be meaningful even before a successful connect — a node that
// was only probed still has a rolling RTT — so this does not require ConnectOK
// to be nonzero, only that lastAutoNodeKey has been set at all (which happens
// on connect, not on probe; see the field comment on App.lastAutoNodeKeyMu).
func (a *App) GetAutoGroupStatus(proxyID string) AutoGroupStatus {
	key := a.getLastAutoNodeKey()
	if key == "" {
		return AutoGroupStatus{}
	}

	a.autoCandidatesMu.Lock()
	cached := a.autoCandidates[proxyID]
	a.autoCandidatesMu.Unlock()

	var node *config.ProxyEntry
	for i := range cached {
		if proxy.AutoNodeKey(cached[i]) == key {
			node = &cached[i]
			break
		}
	}
	if node == nil {
		return AutoGroupStatus{}
	}

	st := proxy.LookupNodeStat(key)
	if st.EWMARTTms <= 0 {
		return AutoGroupStatus{}
	}
	return AutoGroupStatus{
		NodeName: node.Name,
		NodeIP:   node.IP,
		RTTms:    int64(st.EWMARTTms + 0.5),
		Known:    true,
	}
}

// ResolveAutoCandidates returns the ranked connect candidates for an entry.
//
// This is the single selection entry point: the tray path and the frontend
// both call it. Before it existed the two disagreed — the frontend ranked by
// its cached ping sweep while the tray re-probed serially — so any improvement
// to selection had to be made twice or it silently missed one of them.
//
// Non-AUTO entries resolve to themselves. An AUTO head with no reachable
// member resolves to NOTHING — see the empty-ranked branch below for why the
// head itself is not a usable answer.
func (a *App) ResolveAutoCandidates(proxyID string) []config.ProxyEntry {
	out, _, _ := a.resolveAutoCandidatesWithDiag(proxyID)
	return out
}

// resolveAutoCandidatesWithDiag is ResolveAutoCandidates plus the sweep's own
// diagnostics and the group head it resolved.
//
// The exported form deliberately returns only the list: it is bound to the
// frontend, and a probe table is not something the UI should be handed. The
// mid-session recheck (autoRecheckOnce) is the one caller that needs more than
// the order — it needs the margin between the node in use and the winner, and
// that lives in diag.Scores.
func (a *App) resolveAutoCandidatesWithDiag(proxyID string) ([]config.ProxyEntry, proxy.AutoProbeDiagnostics, *config.ProxyEntry) {
	a.resolvingConnect.Add(1)
	defer a.resolvingConnect.Add(-1)
	var noDiag proxy.AutoProbeDiagnostics
	if a.config == nil {
		return nil, noDiag, nil
	}
	cfg := a.config.GetConfig()

	var head *config.ProxyEntry
	for i := range cfg.Proxies {
		if cfg.Proxies[i].ID == proxyID {
			head = &cfg.Proxies[i]
			break
		}
	}
	if head == nil {
		return nil, noDiag, nil
	}
	if !strings.EqualFold(head.Type, "AUTO") {
		if relayCandidates := a.resolveRelayPairCandidates(*head); len(relayCandidates) > 0 {
			return relayCandidates, noDiag, head
		}
		return []config.ProxyEntry{*head}, noDiag, head
	}

	memberIDs := extractAutoMembers(head.Extra)
	members := make([]config.ProxyEntry, 0, len(memberIDs))
	for _, id := range memberIDs {
		if id == "" {
			continue
		}
		for i := range cfg.Proxies {
			if cfg.Proxies[i].ID == id {
				members = append(members, cfg.Proxies[i])
				break
			}
		}
	}

	// The per-member probe table that used to be logged here is gone: it
	// printed one "name [TYPE] host:port — NNms" row per node, so a single tray
	// click published the provider's entire backend list to a log the user can
	// export. The diag phases it was built from are dropped with it; what a
	// user actually needs — which node was picked — is the one line below.
	// CountProbeableNodes, not len(members): the sweep drops SECTION labels and
	// address-less rows before dialing anything (see isProbeableNode), and this
	// line exists precisely to state an honest measured figure — reporting the
	// raw member count would be the one number in it that is not true.
	probeable := proxy.CountProbeableNodes(members)
	ranked, diag := proxy.RankAutoCandidates(a.ctx, members, a.getLastAutoNodeKey())
	if a.log != nil {
		a.log.Info(formatAutoSweepTimingLine(head.Name, probeable, diag))
	}

	// Cache the member entries before the identity stamp below overwrites their
	// ID and Name. ReportAutoConnectOutcome must rebuild the exact same
	// AutoNodeKey the probe used, and that key hashes Username, Password and
	// Extra as well as the address — the UI only ever tells us an address, so
	// without the full entry here the reported outcome would land under a key
	// that never matches and a node's history would split in two.
	a.autoCandidatesMu.Lock()
	a.autoCandidates[head.ID] = ranked
	a.autoCandidatesMu.Unlock()

	if len(ranked) == 0 {
		if a.log != nil {
			// probeable, not len(memberIDs), for the same reason as the timing
			// line above: an unresolvable member ID or a SECTION label was
			// never dialed, so counting it here would overstate how many nodes
			// actually failed.
			a.log.Error(fmt.Sprintf("[PROXY] AUTO «%s»: ни один из %d узлов не доступен — подключаться не к чему",
				strings.TrimSpace(head.Name), probeable))
		}
		// Deliberately NOT falling back to the head itself, which is what this
		// used to do. The head is a group marker: no address, no port, no
		// protocol. buildProxyOutbound has no case for type AUTO, so it built
		// an http outbound with an empty server; sing-box started on that
		// config without complaint and the app announced "Подключено (AUTO)"
		// over a tunnel where every connection failed with "invalid address"
		// (2026-09-05 logs). An empty result is the honest answer — the tray
		// and the frontend both already have a path for "nothing to connect
		// to", and a named failure beats a green button that lies.
		return nil, diag, head
	}

	// Keep the AUTO head's identity on every candidate: manager.Connect
	// branches its log output on SubscriptionURL != "", and the UI keys the
	// row by the head's ID. Without this the logs leak the member host:port.
	out := make([]config.ProxyEntry, 0, len(ranked))
	for _, c := range ranked {
		c.ID = head.ID
		c.Name = head.Name
		if strings.TrimSpace(c.SubscriptionURL) == "" {
			c.SubscriptionURL = head.SubscriptionURL
		}
		if strings.TrimSpace(c.Provider) == "" {
			c.Provider = head.Provider
		}
		out = append(out, c)
	}
	if a.log != nil {
		// ranked[0], not out[0]: the loop above stamps the AUTO head's name
		// onto every candidate, which would report the group instead of the
		// member that won. proxyLogLabel keeps the member's own name and
		// country while leaving its address out.
		a.log.Info(formatAutoPickLine(head.Name, len(out), ranked[0]))
	}
	return out, diag, head
}

// warmupAutoGroupAsync pre-warms the AUTO sweep cache in the background so that
// clicking Connect on an AUTO group can start immediately from cache instead of
// blocking on a cold two-phase probe. When proxyID is empty, warms the selected
// AUTO group (if any) and up to 3 total AUTO groups sequentially in one
// background goroutine so switching to another AUTO group (e.g. Cascade) is
// also instant. Safe to call repeatedly: RankAutoCandidates deduplicates
// in-flight sweeps and returns immediately on a warm cache hit.
func (a *App) warmupAutoGroupAsync(proxyID string) {
	a.warmupAutoGroupAsyncDelayed(proxyID, 0)
}

func (a *App) warmupAutoGroupAsyncDelayed(proxyID string, delay time.Duration) {
	if a.config == nil || a.ctx == nil {
		return
	}
	cfg := a.config.GetConfig()
	targetID := strings.TrimSpace(proxyID)

	const maxWarmupGroups = 3
	var groups [][]config.ProxyEntry
	seenHeads := map[string]struct{}{}

	collectGroup := func(head config.ProxyEntry, allowCascade bool) {
		if !strings.EqualFold(head.Type, "AUTO") {
			return
		}
		if _, dup := seenHeads[head.ID]; dup {
			return
		}
		seenHeads[head.ID] = struct{}{}
		memberIDs := extractAutoMembers(head.Extra)
		if len(memberIDs) == 0 {
			return
		}
		members := make([]config.ProxyEntry, 0, len(memberIDs))
		for _, id := range memberIDs {
			if id == "" {
				continue
			}
			for i := range cfg.Proxies {
				if cfg.Proxies[i].ID == id {
					members = append(members, cfg.Proxies[i])
					break
				}
			}
		}
		if !allowCascade && groupHasCascade(head, members) {
			return
		}
		if proxy.CountProbeableNodes(members) > 0 {
			groups = append(groups, members)
		}
	}

	if targetID != "" {
		for i := range cfg.Proxies {
			if cfg.Proxies[i].ID == targetID {
				collectGroup(cfg.Proxies[i], true)
				break
			}
		}
	} else {
		if selID := strings.TrimSpace(cfg.Settings.LastSelectedProxyID); selID != "" {
			for i := range cfg.Proxies {
				if cfg.Proxies[i].ID == selID {
					collectGroup(cfg.Proxies[i], true)
					break
				}
			}
		}
		for i := range cfg.Proxies {
			if len(groups) >= maxWarmupGroups {
				break
			}
			if strings.EqualFold(cfg.Proxies[i].Type, "AUTO") {
				// Non-selected cascade AUTO groups spin up many throwaway
				// sing-box engines over pingEngineSem — only warm them when
				// explicitly selected, never speculatively in the background.
				collectGroup(cfg.Proxies[i], false)
			}
		}
	}

	if len(groups) == 0 {
		return
	}
	if a.netmon != nil {
		if st := a.netmon.GetStatus(); st.CheckedAt != 0 && !st.Online {
			return
		}
	}
	ctx := a.ctx
	prevKey := a.getLastAutoNodeKey()
	go func() {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			if a.netmon != nil {
				if st := a.netmon.GetStatus(); st.CheckedAt != 0 && !st.Online {
					return
				}
			}
		}
		for _, members := range groups {
			if ctx.Err() != nil {
				return
			}
			// Never contend with an in-flight connect (e.g. startup auto-connect
			// resolving a cascade relay pair over pingEngineSem). Only explicit
			// single-group warmups (targetID != "") run immediately.
			if targetID == "" {
				waitDeadline := time.Now().Add(15 * time.Second)
				for time.Now().Before(waitDeadline) {
					establishing := false
					if a.proxy != nil {
						_, establishing = a.proxy.SessionState()
					}
					if !establishing && !a.HasPendingConnect() && a.resolvingConnect.Load() == 0 {
						break
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(300 * time.Millisecond):
					}
				}
			}
			if ctx.Err() != nil {
				return
			}
			proxy.RankAutoCandidates(ctx, members, prevKey)
		}
	}()
}

func groupHasCascade(head config.ProxyEntry, members []config.ProxyEntry) bool {
	for _, word := range strings.Fields(head.Name) {
		if strings.EqualFold(word, "Каскад") || strings.EqualFold(word, "Cascade") {
			return true
		}
	}
	for _, m := range members {
		for _, field := range []string{m.Name, m.AutoGroup} {
			for _, word := range strings.Fields(field) {
				if strings.EqualFold(word, "Каскад") || strings.EqualFold(word, "Cascade") {
					return true
				}
			}
		}
	}
	return false
}

func (a *App) isAutoProxyID(proxyID string) bool {
	if a.config == nil {
		return false
	}
	id := strings.TrimSpace(proxyID)
	if id == "" {
		return false
	}
	for _, p := range a.config.GetConfig().Proxies {
		if p.ID == id {
			return strings.EqualFold(p.Type, "AUTO")
		}
	}
	return false
}

// autoRecheckInterval is how often a live AUTO session re-measures its group.
//
// Fifteen minutes is a compromise between two real costs. Too often and the
// app hammers the provider with full sweeps — a probe storm is how a source
// gets rate-limited or banned, which is a failure mode this project has
// already paid for once. Too rarely and "the auto group picks the best node"
// quietly means "picked the best node at the moment you clicked, hours ago".
const autoRecheckInterval = 15 * time.Minute

// autoRecheckSwitchMargin is how much better a rival must score before the
// session moves to it.
//
// The current node already carries autoTolerance (50) as a head start, which
// is enough to stop two near-identical nodes trading places on every
// evaluation. This is a much larger bar on top of that, because the two
// decisions are not comparable: reordering a list costs nothing, while acting
// on the reorder drops every open connection — a download, a call, a game.
// At 400 the rival has to be better by more than the entire throughput term
// can express, i.e. visibly better rather than measurably better.
const autoRecheckSwitchMargin = 400.0

// autoRecheckConfirmations is how many consecutive evaluations must agree
// before a merely-slower node is replaced. Two, at the interval above, means
// half an hour of consistent evidence — a lone bad sweep (congestion, a
// probe storm, a Wi-Fi hiccup) cannot move the session on its own.
//
// A node that has stopped answering entirely does not go through this: there
// is nothing to confirm about a node that is gone, and making the user wait
// out a confirmation window on a dead session would be the opposite of the
// point.
const autoRecheckConfirmations = 2

// autoRecheckVerdict decides whether a live session should move to bestKey,
// and returns the updated confirmation streak.
//
// A non-empty reason means switch, and the streak is reset with it. Split out
// as a pure function because this is the whole risk of the feature in four
// lines: everything around it is plumbing, while getting this wrong means
// either a session that reconnects on noise or one that never moves at all.
func autoRecheckVerdict(currentKey, bestKey string, scores map[string]float64, streak int) (reason string, newStreak int) {
	currentScore, scored := scores[currentKey]
	if !scored {
		// The node in use did not survive its own group's sweep — it is not in
		// the ranking at all. There is nothing to confirm about a node that has
		// stopped answering, and making the user sit out a confirmation window
		// on it would defeat the point.
		return "узел перестал отвечать на пробы", 0
	}
	if currentScore-scores[bestKey] < autoRecheckSwitchMargin {
		// Includes the ordinary case where the current node simply lost its
		// first place by a hair. Reordering is free; acting on it is not.
		return "", 0
	}
	streak++
	if streak < autoRecheckConfirmations {
		return "", streak
	}
	return "текущий узел стабильно проигрывает", 0
}

// runAutoRecheckLoop re-evaluates a live AUTO group's choice for as long as the
// app runs.
//
// One long-lived goroutine that checks the preconditions on every tick, rather
// than a loop started and stopped around each connection: there is no state to
// keep in sync, nothing to leak, and no way for a missed stop to leave a timer
// probing a group the user has since left.
func (a *App) runAutoRecheckLoop() {
	ticker := time.NewTicker(autoRecheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			a.autoRecheckOnce()
		}
	}
}

// autoRecheckOnce runs one evaluation of the AUTO group currently in use and
// switches node if the evidence is decisive. A no-op unless every precondition
// holds, which is the common case.
func (a *App) autoRecheckOnce() {
	if a.proxy == nil || a.config == nil {
		return
	}
	cfg := a.config.GetConfig()
	if !cfg.Settings.EffectiveAutoNodeRecheck() {
		return
	}
	// SessionState, not GetStatus: GetStatus advances the traffic-speed
	// sampling window, so polling it here would quietly corrupt the speed the
	// UI shows. `establishing` means a connect is already in flight — the
	// user's or a previous recheck's — and sweeping then would measure a
	// network mid-teardown before queueing a second connect behind the first.
	connected, establishing := a.proxy.SessionState()
	if !connected || establishing {
		return
	}
	currentKey := a.getLastAutoNodeKey()
	if currentKey == "" {
		return // not on an AUTO member
	}

	headID := strings.TrimSpace(cfg.Settings.LastSelectedProxyID)
	if headID == "" {
		return
	}
	var head *config.ProxyEntry
	for i := range cfg.Proxies {
		if cfg.Proxies[i].ID == headID && strings.EqualFold(cfg.Proxies[i].Type, "AUTO") {
			head = &cfg.Proxies[i]
			break
		}
	}
	if head == nil {
		return // the selected entry is a plain server, or has gone away
	}

	candidates, diag, _ := a.resolveAutoCandidatesWithDiag(headID)
	if len(candidates) == 0 {
		// The whole group is unreachable. Switching is not an option and
		// tearing the session down would replace a working-ish node with
		// nothing; the health watchdog owns genuinely dead sessions.
		return
	}
	// Keys come from the unstamped cache, never from the returned candidates:
	// the stamping fills in an empty SubscriptionURL from the head, and that
	// field is hashed into the key. See autoOutcomeKey.
	bestKey := a.autoOutcomeKey(headID, true, 0)
	if bestKey == "" || bestKey == currentKey {
		a.autoRecheckStreak = 0
		return
	}

	reason, streak := autoRecheckVerdict(currentKey, bestKey, diag.Scores, a.autoRecheckStreak)
	a.autoRecheckStreak = streak
	if reason == "" {
		if streak > 0 && a.log != nil {
			a.log.Info(fmt.Sprintf("[PROXY] AUTO «%s»: есть узел заметно лучше текущего (%d/%d подтверждений)",
				strings.TrimSpace(head.Name), streak, autoRecheckConfirmations))
		}
		return
	}

	if a.log != nil {
		a.log.Info(fmt.Sprintf("[PROXY] AUTO «%s»: %s — переключаюсь на лучший узел группы",
			strings.TrimSpace(head.Name), reason))
	}
	if err := a.connectCandidates(headID, true, candidates, cfg, "AUTO"); err != nil && a.log != nil {
		a.log.Warning(fmt.Sprintf("[PROXY] AUTO «%s»: переключение не удалось (%v)",
			strings.TrimSpace(head.Name), err))
	}
}

func (a *App) connectFromTray(proxyID string) error {
	if proxyID == "" || a.config == nil {
		return fmt.Errorf("proxy id is empty")
	}
	cfg := a.config.GetConfig()
	// Detect ID duplicates in cfg.Proxies — they cause the wrong entry to
	// match here and silently route the user to a different server. Manual
	// proxies use Date.now()+index (frontend) while subscription members use
	// time.Now().UnixMilli()+index (backend); both can collide if produced in
	// the same millisecond window. When we hit a duplicate we still pick the
	// first match (legacy behaviour) but warn loudly so the user can clean
	// the config instead of chasing a phantom server selection bug.
	var selected *config.ProxyEntry
	matchCount := 0
	for i := range cfg.Proxies {
		if cfg.Proxies[i].ID == proxyID {
			matchCount++
			if selected == nil {
				selected = &cfg.Proxies[i]
			}
		}
	}
	if selected == nil {
		if a.log != nil {
			a.log.Error(fmt.Sprintf("[TRAY] клик по серверу id=%s — записи нет в конфигурации (%d прокси загружено)", proxyID, len(cfg.Proxies)))
		}
		return fmt.Errorf("proxy %s not found", proxyID)
	}
	if matchCount > 1 && a.log != nil {
		a.log.Warning(fmt.Sprintf("[TRAY] коллизия ID: %d записей делят id=%s — будет использована первая (%s). Удалите дубликаты в списке прокси.",
			matchCount, proxyID, proxyLogLabel(*selected)))
	}

	isAuto := strings.EqualFold(selected.Type, "AUTO")

	clickedLabel := strings.TrimSpace(selected.Name)
	if clickedLabel == "" {
		if selected.IP != "" {
			clickedLabel = fmt.Sprintf("%s:%d", selected.IP, selected.Port)
		} else {
			clickedLabel = proxyID
		}
	}
	if a.log != nil {
		a.log.Info(fmt.Sprintf("[TRAY] клик по «%s» (id=%s, type=%s)", clickedLabel, proxyID, selected.Type))
	}

	// ResolveAutoCandidates is the single selection entry point shared with
	// the frontend: for a non-AUTO entry it resolves to itself, for an AUTO
	// head it returns up to 5 members ranked best-first. Consuming it here
	// (instead of resolving one member and giving up, as the tray used to)
	// gives the tray the same failover the frontend already had.
	candidates := a.ResolveAutoCandidates(proxyID)
	if len(candidates) == 0 {
		// For an AUTO group this is now reachable in production (the sweep
		// found no usable member and no longer falls back to the head), so the
		// message has to say what actually happened instead of naming an
		// internal id the user has never seen.
		if isAuto {
			return fmt.Errorf("авто-группа «%s»: ни один узел не отвечает — подключаться не к чему", clickedLabel)
		}
		return fmt.Errorf("proxy %s not resolvable", proxyID)
	}

	cfg.Settings.LastSelectedProxyID = proxyID
	if err := a.config.SaveConfig(cfg); err != nil {
		return err
	}

	return a.connectCandidates(proxyID, isAuto, candidates, cfg, "TRAY")
}

// connectCandidates walks a ranked candidate list, connecting to the first one
// that comes up and recording every outcome against the node it belongs to.
//
// Shared by the tray click and the mid-session AUTO recheck. The recheck must
// not get a weaker path than a click: it tears down a working session to make
// the switch, so "the replacement did not come up" has to fall through to the
// next candidate rather than strand the user, and the kill switch has to stay
// armed across the gap. That is all here, and duplicating it for one caller is
// how the two would drift.
//
// origin only labels the log lines. cfg supplies routing rules and the kill
// switch flag; it is passed in rather than re-read so a caller that already
// wrote to the config acts on the same snapshot it saved.
func (a *App) connectCandidates(proxyID string, isAuto bool, candidates []config.ProxyEntry, cfg config.AppConfig, origin string) error {
	// SubscriptionURL/Provider MUST be propagated: manager.Connect branches
	// log output on SubscriptionURL != "" — without this the user sees the
	// raw member IP in logs whenever they connect via the tray (which is
	// exactly the leak the user complained about for AUTO routing).
	var lastErr error
	for i, candidate := range candidates {
		if i > 0 {
			if a.log != nil {
				if isAuto {
					a.log.Info(fmt.Sprintf("[%s] AUTO: узел не поднялся, пробуем следующий — %s", origin, proxyLogLabel(candidate)))
				} else {
					a.log.Info(fmt.Sprintf("[%s] Основной релей не поднялся, пробуем резервный — %s", origin, proxyLogLabel(candidate)))
				}
			}
			// Only tear down if the previous failed attempt somehow left a
			// session running (connectOnce already stops the engine and reverts
			// DNS on failure, so an unconditional Disconnect() here just wasted
			// another sysProxy/sysDNS pass between failover candidates).
			if a.proxy != nil {
				if conn, est := a.proxy.SessionState(); conn || est {
					_ = a.proxy.Disconnect()
				}
			}
		}
		result, err := a.Connect(proxy.ProxyConfig{
			ID:              candidate.ID,
			IP:              candidate.IP,
			Port:            candidate.Port,
			Type:            candidate.Type,
			Username:        candidate.Username,
			Password:        candidate.Password,
			URI:             candidate.URI,
			Extra:           candidate.Extra,
			SubscriptionURL: candidate.SubscriptionURL,
		}, cfg.RoutingRules, cfg.Settings.KillSwitch)
		// key is "" (and every RecordConnectOutcome/setLastAutoNodeKey call
		// below a silent no-op) unless this is an AUTO group — mirrors the
		// frontend's `if (isAuto)` guard in useDaemonControl.js. A plain
		// server connected from the tray has no AUTO cache to report into;
		// recording one would overwrite the global lastAutoNodeKey with a key
		// no AUTO group's cache contains (every row would then read Known
		// but resolve to nothing) and pile junk entries into node_stats.json.
		// See autoOutcomeKey for why the key comes from the cache, not from
		// AutoNodeKey(candidate) directly.
		key := a.autoOutcomeKey(proxyID, isAuto, i)
		if err != nil {
			// Never pass err.Error() — it embeds the remote address and this
			// store is written to disk unencrypted. sanitizeStatReason in
			// nodestats.go is the backstop, but call sites must not rely on it.
			if key != "" {
				proxy.RecordConnectOutcome(key, false, "error")
			}
			lastErr = err
			continue
		}
		if result.Success {
			if key != "" {
				proxy.RecordConnectOutcome(key, true, "")
				a.setLastAutoNodeKey(key)
			}
			a.refreshTrayProxyList()
			return nil
		}
		// result.Message is a user-facing Russian string that can contain a
		// host:port — same leak concern as err.Error() above.
		if key != "" {
			proxy.RecordConnectOutcome(key, false, "error")
		}
		lastErr = errors.New(result.Message)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no candidate connected")
	}
	// Every candidate failed. Unlike the between-candidates case above, there
	// is no next attempt left to protect, so the reason to keep the kill
	// switch armed and the engine silent is gone — and leaving it that way
	// would strand the user behind firewall rules with no engine running and
	// nothing telling the UI it's disconnected. Run the full Disconnect() here
	// to restore the pre-failover end state: kill switch disabled, tray/title
	// reset, proxy:disconnected emitted. a.Disconnect() itself no-ops when
	// a.proxy is nil.
	_ = a.Disconnect()
	return lastErr
}

// resolveProxyID returns the canonical ID for a ProxyConfig. Callers must
// populate proxyDTO.ID — the (IP, Port, Type) fallback exists only to
// tolerate legacy code paths that built a ProxyConfig manually. The fallback
// is unsafe when two subscriptions share the same address (typical for
// Hysteria2 backbones), so a hit there is logged as a warning to surface
// missing ID propagation early.
func (a *App) resolveProxyID(proxyDTO proxy.ProxyConfig) string {
	if proxyDTO.ID != "" {
		return proxyDTO.ID
	}
	if a.config == nil {
		return ""
	}
	cfg := a.config.GetConfig()
	for _, p := range cfg.Proxies {
		if p.IP == proxyDTO.IP && p.Port == proxyDTO.Port && strings.EqualFold(p.Type, proxyDTO.Type) {
			if a.log != nil {
				a.log.Warning(fmt.Sprintf("[PROXY] resolveProxyID: fallback по (IP,Port,Type) для %s %s → id=%s (ID не передан, возможен выбор не того сервера)", strings.ToUpper(proxyDTO.Type), proxyLogLabel(p), p.ID))
			}
			return p.ID
		}
	}
	return ""
}

// resolveProxyDisplayName returns the human-readable proxy name (e.g.
// "Австрия | TROJAN TCP | №2") used in the window/taskbar title.
// ProxyConfig itself doesn't carry Name — it's stored in config.ProxyEntry,
// so we look it up by ID or (IP, Port, Type). Falls back to "IP:Port".
func (a *App) resolveProxyDisplayName(proxyDTO proxy.ProxyConfig) string {
	if a.config != nil {
		cfg := a.config.GetConfig()
		for _, p := range cfg.Proxies {
			match := (proxyDTO.ID != "" && p.ID == proxyDTO.ID) ||
				(p.IP == proxyDTO.IP && p.Port == proxyDTO.Port && strings.EqualFold(p.Type, proxyDTO.Type))
			if match && strings.TrimSpace(p.Name) != "" {
				return strings.TrimSpace(p.Name)
			}
		}
	}
	return fmt.Sprintf("%s:%d", proxyDTO.IP, proxyDTO.Port)
}

// setWindowTitleConnected updates the OS window/taskbar title to reflect the
// active proxy. Format: "ResultV — {server name}". Safe to call before ctx is
// initialized.
func (a *App) setWindowTitleConnected(proxyDTO proxy.ProxyConfig) {
	if a.ctx == nil {
		return
	}
	wailsRuntime.WindowSetTitle(a.ctx, "ResultV — "+a.resolveProxyDisplayName(proxyDTO))
}

func (a *App) setWindowTitleDisconnected() {
	if a.ctx == nil {
		return
	}
	wailsRuntime.WindowSetTitle(a.ctx, "ResultV")
}

func (a *App) setWindowTitleKillSwitch() {
	if a.ctx == nil {
		return
	}
	wailsRuntime.WindowSetTitle(a.ctx, "ResultV — Kill Switch")
}

func (a *App) initSmartBlockedDomains(userDataPath, rootDir string) {
	if a.proxy == nil {
		return
	}
	cachePath := filepath.Join(userDataPath, "blocked_cache.json")
	cidrCachePath := filepath.Join(userDataPath, "blocked_cidr_cache.json")
	localPaths := []string{
		filepath.Join(rootDir, "list-general.txt"),
		filepath.Join(rootDir, "list-google.txt"),
	}
	a.smartProvider = proxy.NewHTTPBlockedListProvider(userDataPath)
	router := a.proxy.GetRouter()

	// Apply last-session's lists from cache INSTANTLY — no network, so the user
	// waits nothing and Smart mode has its block-list populated before the
	// frontend auto-connect snapshots it into the live route. Loading remotely
	// here (the old behaviour) blocked startup for ~40s on a post-crash restart
	// while a stale DNS override starved the fetch, and connect meanwhile baked in
	// an empty list — sending YouTube & co. direct. The remote refresh now runs
	// in the background, after leftover cleanup, via startSmartBlockedRefresh.
	domRes := proxy.LoadCachedBlockedDomains(cachePath, localPaths...)
	if router != nil && len(domRes.Domains) > 0 {
		router.SetBlockedDomains(domRes.Domains)
	}
	// Пользовательские «сайты через VPN» из конфига объединяются с
	// block-листами до auto-connect — иначе первый route их не увидит.
	if router != nil {
		router.SetCustomBlockedDomains(a.config.GetConfig().RoutingRules.CustomBlockedDomains)
	}
	// Push cached routing-list specs to the proxy manager before auto-connect,
	// mirroring the block-list cache-first load above — the first connect must
	// see any lists fetched in a prior session.
	a.syncRoutingListSpecs()
	if domRes.Country != "" {
		a.log.Info(fmt.Sprintf("[SMART] Источник списков: %s (%s), записей: %d", domRes.Source, strings.ToUpper(domRes.Country), len(domRes.Domains)))
	} else {
		a.log.Info(fmt.Sprintf("[SMART] Источник списков: %s, записей: %d", domRes.Source, len(domRes.Domains)))
	}

	// IP-subnet block-list (Telegram MTProto + Discord voice): these clients
	// dial their servers by IP with no domain/SNI, so domain rules can't catch
	// them — Smart mode needs the ranges. Cache-first, always resolves (static
	// fallback).
	cidrRes := proxy.LoadCachedBlockedCIDRs(cidrCachePath)
	if router != nil && len(cidrRes.CIDRs) > 0 {
		router.SetBlockedCIDRs(cidrRes.CIDRs)
	}
	a.log.Info(fmt.Sprintf("[SMART] IP-подсети (Telegram+Discord): источник %s, записей: %d", cidrRes.Source, len(cidrRes.CIDRs)))

	a.startSmartBlockedRefresh(cachePath, cidrCachePath)
	a.startRoutingListRefresh()
	if a.proxy != nil {
		go a.proxy.PrecompileSmartRuleSet(userDataPath)
	}
}

// waitForLeftoverCleanup blocks until startup leftover recovery has restored OS
// network state (so the DNS override from a prior crash is gone) or the cap
// elapses — whichever first. Bounded so a stuck/elevation-blocked cleanup never
// strands the refresh; the cache is already applied, so a missed refresh is
// harmless.
func (a *App) waitForLeftoverCleanup(max time.Duration) {
	if a.leftoverDone == nil {
		return
	}
	timer := time.NewTimer(max)
	defer timer.Stop()
	select {
	case <-a.leftoverDone:
	case <-timer.C:
	case <-a.ctx.Done():
	}
}

func (a *App) startSmartBlockedRefresh(cachePath, cidrCachePath string) {
	if a.ctx == nil || a.proxy == nil || a.smartProvider == nil {
		return
	}
	go func() {
		// Initial refresh: wait (bounded) for leftover cleanup so the network
		// fetch runs only after a post-crash DNS override is reverted — otherwise
		// every source times out and we needlessly burn ~40s. Updates the router
		// for the NEXT connect (sing-box has no in-place route reload, so the live
		// session keeps its snapshot; a rare upstream list change applies on the
		// user's next reconnect).
		a.waitForLeftoverCleanup(15 * time.Second)
		a.refreshSmartBlockedOnce(cachePath, cidrCachePath)

		ticker := time.NewTicker(12 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-a.ctx.Done():
				return
			case <-ticker.C:
				a.refreshSmartBlockedOnce(cachePath, cidrCachePath)
			}
		}
	}()
}

// refreshSmartBlockedOnce fetches the block-lists remotely and, on success,
// applies them to the router (for the next connect) and re-persists the cache.
// Bounded by its own deadline so a slow/hung source can't run unbounded.
func (a *App) refreshSmartBlockedOnce(cachePath, cidrCachePath string) {
	ctx, cancel := context.WithTimeout(a.ctx, 60*time.Second)
	defer cancel()

	res := proxy.RefreshRemoteBlockedDomains(ctx, a.smartProvider, cachePath)
	if res.Err != nil {
		a.log.Warning(fmt.Sprintf("[SMART] Не удалось обновить списки: %v", res.Err))
	} else {
		router := a.proxy.GetRouter()
		if router != nil && len(res.Domains) > 0 {
			router.SetBlockedDomains(res.Domains)
		}
		if res.Country != "" {
			a.log.Info(fmt.Sprintf("[SMART] Списки обновлены (%s), записей: %d", strings.ToUpper(res.Country), len(res.Domains)))
		} else {
			a.log.Info(fmt.Sprintf("[SMART] Списки обновлены, записей: %d", len(res.Domains)))
		}
		// Compile the fresh effective list (including custom domains and floor)
		// off the connect path and warm Manager's cache, so the next connect
		// matches the exact same hash instead of recompiling ~78k domains (~220ms).
		if a.proxy != nil {
			go a.proxy.PrecompileSmartRuleSet(a.getUserDataPath())
		}
	}

	cidrRes := proxy.ResolveBlockedCIDRs(ctx, a.smartProvider, cidrCachePath)
	if cidrRes.Source == "remote" {
		router := a.proxy.GetRouter()
		if router != nil && len(cidrRes.CIDRs) > 0 {
			router.SetBlockedCIDRs(cidrRes.CIDRs)
		}
		a.log.Info(fmt.Sprintf("[SMART] IP-подсети обновлены, записей: %d", len(cidrRes.CIDRs)))
	} else if cidrRes.Err != nil {
		a.log.Warning(fmt.Sprintf("[SMART] Не удалось обновить IP-подсети: %v", cidrRes.Err))
	}
}

func (a *App) prepareForUpdateInstall() error {
	// Abort any in-flight connect attempt so update teardown is deterministic.
	a.CancelConnect()
	if err := a.Disconnect(); err != nil {
		return fmt.Errorf("disconnect before update install: %w", err)
	}
	// Always call Disable() before installer handover. This mirrors shutdown():
	// stale in-memory state must not leave firewall rules behind.
	if a.killSwitch != nil {
		if err := a.killSwitch.Disable(); err != nil {
			return fmt.Errorf("disable kill switch before update install: %w", err)
		}
	}
	return nil
}

// StartUpdate begins the in-app update: check manifest → download → verify → install.
// Progress and status are emitted as Wails events:
//   - update:progress  { downloaded, total, speedBps }
//   - update:verifying (no payload)
//   - update:verified  (no payload)
//   - update:installing (no payload)
//   - update:failed    { stage, message }
//
// If another update is already in progress this call is a no-op.
func (a *App) StartUpdate() {
	a.updateMu.Lock()
	if a.updateCancel != nil {
		a.updateMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.updateCancel = cancel
	a.updateMu.Unlock()

	go func() {
		defer func() {
			a.updateMu.Lock()
			a.updateCancel = nil
			a.updateMu.Unlock()
		}()

		emit := func(event string, payload interface{}) {
			if a.ctx != nil {
				wailsRuntime.EventsEmit(a.ctx, event, payload)
			}
		}
		failEvent := func(stage, message string) {
			emit("update:failed", map[string]interface{}{
				"stage": stage, "message": message,
			})
		}

		u := a.newUpdater()

		manifest, err := u.Check(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failEvent("check", err.Error())
			return
		}

		asset := manifest.ResolveAsset()
		if asset == nil {
			failEvent("check", "no in-app update available for this platform")
			return
		}

		path, err := u.Download(ctx, asset, func(downloaded, total int64, speedBps float64) {
			emit("update:progress", map[string]interface{}{
				"downloaded": downloaded,
				"total":      total,
				"speedBps":   speedBps,
			})
		})
		if err != nil {
			if ctx.Err() != nil {
				failEvent("download", "download cancelled")
				return
			}
			failEvent("download", err.Error())
			return
		}

		emit("update:verifying", nil)

		if err := u.Verify(path, asset.SHA256); err != nil {
			failEvent("verify", err.Error())
			return
		}

		emit("update:verified", nil)
		if err := a.prepareForUpdateInstall(); err != nil {
			failEvent("install", err.Error())
			return
		}

		emit("update:installing", nil)
		if err := u.Install(path); err != nil {
			failEvent("install", err.Error())
			return
		}
		// Install is staged. Gracefully quit through Wails so OnShutdown runs
		// and all proxy/kill-switch cleanup mirrors a normal app exit.
		emit("update:restarting", nil)
		time.Sleep(300 * time.Millisecond) // let the event reach the frontend
		// Ensure BeforeClose allows real process exit (not "hide to tray"),
		// otherwise the updater handover script cannot replace the running exe.
		recordExit("restart after update")
		a.markQuitRequested()
		wailsRuntime.Quit(a.ctx)
	}()
}

// CancelUpdate cancels an in-progress update download.
// Has no effect if no update is running.
func (a *App) CancelUpdate() {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	if a.updateCancel != nil {
		a.updateCancel()
	}
}
