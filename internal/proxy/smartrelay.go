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
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	// Псевдоним обязателен: пакет здесь сам называется proxy, и импорт под тем
	// же именем читался бы как обращение к себе.
	socksproxy "golang.org/x/net/proxy"

	"resultproxy-wails/internal/verdict"
)

const (
	// smartRelayFlushDelay — задержка перед записью файла rule-set после
	// изменения. Загрузка одной страницы учит десяток имён; писать файл
	// десять раз подряд значит десять раз дёрнуть fswatch ядра.
	smartRelayFlushDelay = 2 * time.Second
	// smartRelayStoreInterval — как часто хешированный стор уходит на диск.
	// Реже, чем rule-set: его никто не читает на ходу, а запись дороже.
	smartRelayStoreInterval = 60 * time.Second
	// smartRelayHeaderTimeout — сколько ждём заголовок CONNECT. Клиент здесь
	// не человек, а аутбаунд ядра: он пишет запрос сразу.
	smartRelayHeaderTimeout = 10 * time.Second
	// smartRelayHeaderBudget — потолок на строку CONNECT вместе с заголовками.
	// Без него единственной границей остаётся десятисекундный дедлайн, а loopback
	// на Android доступен любому приложению устройства: десять секунд приёма — это
	// уже заметная память в нашем процессе. Восьми килобайт хватает с запасом:
	// движок шлёт три строки.
	smartRelayHeaderBudget = 8 * 1024
)

// The HTTP relay accepts a route marker from the engine's loopback outbound.
const SmartRelayExitUsername = "socks5-exit"
const SmartRelayExitPassword = "relay"

const smartRelayDirect = -1

var smartRelayExitAuthorization = "Basic " + base64.StdEncoding.EncodeToString(
	[]byte(SmartRelayExitUsername+":"+SmartRelayExitPassword),
)

// SmartRelayOptions — всё, что реле нужно знать о мире.
type SmartRelayOptions struct {
	// DataDir — корень данных приложения (filesDir). Файлы лягут в его
	// подпапку smart/, рядом со Smart-списком.
	DataDir string
	// ListenPort — порт реле; 0 означает «любой свободный» и нужен тестам.
	ListenPort int
	// TunnelPort — порт loopback-инбаунда движка, через который проходит
	// туннельная нога. 0 означает, что доступен только прямой путь.
	TunnelPort     int
	ExitTunnelPort int
	// MemoryOnly — не писать на диск ничего, кроме пустого скелета rule-set
	// (без файла ядро не стартует).
	MemoryOnly bool
	// EgressKey scopes learned verdicts to the active VPN route when non-empty.
	EgressKey string
}

// SmartRelay — loopback-прокси, в который маршрутные правила отправляют всё,
// о чём вердикта ещё нет.
type SmartRelay struct {
	opts      SmartRelayOptions
	listener  net.Listener
	store     *verdict.Store
	health    *directHealth
	probes    *probeGate
	webAssets *smartWebAssets
	ctx       context.Context
	cancel    context.CancelFunc

	// probe вынесен полем, чтобы тест мог ответить без сети.
	probe func(ctx context.Context, host string, gate *probeGate, observer *probeObserver) verdict.Decision

	// inflight держит хосты, по которым проба уже идёт. Загрузка страницы
	// открывает десятки соединений к одному имени разом; без этого каждое
	// начало бы свою пробу и одна страница съела бы весь бюджет намордника.
	inflight  sync.Map
	learnMu   sync.Mutex
	persistMu sync.Mutex

	directMu     sync.Mutex
	activeDirect map[string]map[net.Conn]struct{}

	dirty  chan struct{}
	closed chan struct{}
	wg     sync.WaitGroup

	closeOnce sync.Once
}

// StartSmartRelay поднимает реле и возвращает его уже слушающим.
func StartSmartRelay(opts SmartRelayOptions) (*SmartRelay, error) {
	storePath := SmartVerdictStorePath(opts.DataDir)
	setPath := SmartDirectSetPath(opts.DataDir)

	// Порядок обязателен. Сперва имена из файла, потом стор, потом Rehydrate:
	// плейнтекст в сторе сессионный, и рендер до восстановления стёр бы файл,
	// из которого имена только что пришли.
	names := ReadSmartDirectSet(setPath)
	store, err := verdict.Load(storePath, nil)
	if err != nil {
		return nil, err
	}
	if opts.EgressKey != "" {
		store.SetEgress(opts.EgressKey)
	}
	store.Rehydrate(names)

	if err := EnsureSmartDirectSet(setPath); err != nil {
		return nil, err
	}

	// Reconcile the file used by the engine with the verdict store after
	// expiry or a cache-version change.
	if direct := directNamesOf(store); !opts.MemoryOnly && !slices.Equal(names, direct) {
		if err := RenderSmartDirectSet(setPath, direct); err != nil {
			return nil, err
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(opts.ListenPort))
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	r := &SmartRelay{
		opts:         opts,
		listener:     ln,
		store:        store,
		health:       newDirectHealth(nil),
		probes:       newProbeGate(nil),
		webAssets:    newSmartWebAssets(ctx, store),
		ctx:          ctx,
		cancel:       cancel,
		probe:        probeHost,
		activeDirect: make(map[string]map[net.Conn]struct{}),
		dirty:        make(chan struct{}, 1),
		closed:       make(chan struct{}),
	}
	setProbeInboundPort(opts.TunnelPort)

	r.wg.Add(2)
	go r.acceptLoop()
	go r.flushLoop()
	return r, nil
}

// Port — на каком порту реле в итоге слушает. Тесты просят нулевой и узнают
// ответ здесь.
func (r *SmartRelay) Port() int { return r.listener.Addr().(*net.TCPAddr).Port }

// SetEgress scopes learned verdicts to the active VPN route and updates the
// local direct rule-set if the visible direct set changed.
func (r *SmartRelay) SetEgress(egress string) {
	r.store.SetEgress(egress)
	r.markDirty()
}

// Close останавливает реле и сохраняет выученное.
func (r *SmartRelay) Close() error {
	var err error
	r.closeOnce.Do(func() {
		r.cancel()
		close(r.closed)
		err = r.listener.Close()
		r.wg.Wait()
		// Соединения, ещё живущие в serve(), намеренно не дожидаются. Через
		// реле идёт обычный пользовательский трафик — видео живёт минутами, а
		// Close() зовётся при отключении VPN, и задержка отключения хуже, чем
		// потеря вердикта: непойманное имя стоит одной гонки при следующем
		// заходе, тогда как TTL вердикта — часы и сутки.
		r.persist()
		setProbeInboundPort(0)
	})
	return err
}

func (r *SmartRelay) acceptLoop() {
	defer r.wg.Done()
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			select {
			case <-r.closed:
				return
			default:
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		go r.serve(conn)
	}
}

// markDirty просит записать выученное. Не блокирует: буфер на единицу, и
// второй сигнал до записи ничего не добавляет.
func (r *SmartRelay) markDirty() {
	select {
	case r.dirty <- struct{}{}:
	default:
	}
}

// flushLoop пишет файлы: rule-set — вскоре после изменения, стор — по таймеру.
func (r *SmartRelay) flushLoop() {
	defer r.wg.Done()
	var pending <-chan time.Time
	storeTicker := time.NewTicker(smartRelayStoreInterval)
	defer storeTicker.Stop()
	for {
		select {
		case <-r.closed:
			return
		case <-r.dirty:
			pending = time.After(smartRelayFlushDelay)
		case <-pending:
			pending = nil
			r.renderSet()
		case <-storeTicker.C:
			r.saveStore()
		}
	}
}

func (r *SmartRelay) renderSet() {
	if r.opts.MemoryOnly {
		return
	}
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	if err := RenderSmartDirectSet(SmartDirectSetPath(r.opts.DataDir), directNamesOf(r.store)); err != nil {
		// Молча: файл — кэш. Потеря рендера стоит петли до следующего
		// изменения, отказ реле стоил бы всего трафика.
		_ = err
	}
}

func (r *SmartRelay) saveStore() {
	if r.opts.MemoryOnly {
		return
	}
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	_ = r.store.Save(SmartVerdictStorePath(r.opts.DataDir))
}

func (r *SmartRelay) persist() {
	r.renderSet()
	r.saveStore()
}

// serve обслуживает одно соединение от аутбаунда ядра.
func (r *SmartRelay) serve(client net.Conn) {
	defer client.Close()

	_ = client.SetReadDeadline(time.Now().Add(smartRelayHeaderTimeout))
	reader := bufio.NewReader(client)
	target, useExit, err := readConnectRequest(reader)
	if err != nil {
		return
	}
	_ = client.SetReadDeadline(time.Time{})

	// Клиент присылает первые байты только после ответа 200. По ответу сайта
	// на эти байты реле решает, нужно ли попробовать путь через VPN.
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}

	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return
	}
	tunnelPort := r.opts.TunnelPort
	if useExit && r.opts.ExitTunnelPort != 0 {
		tunnelPort = r.opts.ExitTunnelPort
	}
	addr, _ := netip.ParseAddr(host)
	if addr.IsValid() && isLocalOrNonRoutableAddr(addr) && (!addr.IsLoopback() || !smartRelayAllowLoopbackForTest) {
		r.pipeVia(client, reader, target, smartRelayDirect)
		return
	}
	namedHTTPS := port == "443" && !addr.IsValid()

	scope := r.store.ProbeScope()
	rec, known := lookupSmart(r.store, host, addr)
	choice := choiceFrom(rec, known)
	if namedHTTPS && (choice == chooseRace || (rec.Source == verdict.SourceLearned && choice == chooseDirect)) {
		if asset := r.lookupWebAsset(host); asset != nil {
			assetCtx, cancelAsset := context.WithTimeout(r.ctx, probeRouteTimeout)
			selected := r.selectWebAssetRoute(assetCtx, asset, host, tunnelPort)
			cancelAsset()
			if selected == chooseProxy {
				r.pipeVia(client, reader, target, tunnelPort)
				return
			}
			if selected == chooseDirect && choice == chooseRace {
				r.discoverWebAssets(host, false, tunnelPort)
				r.pipeVia(client, reader, target, smartRelayDirect)
				return
			}
		}
	}
	if choice == chooseDirect && rec.Source == verdict.SourceLearned && namedHTTPS {
		opening, replayable := readSmartClientHello(bufferedConn{Conn: client, r: reader})
		if replayable {
			r.relaySmartOpening(client, reader, target, host, addr, namedHTTPS, tunnelPort, opening, rec, scope)
			return
		}
		if len(opening) > 0 {
			r.pipeVia(client, io.MultiReader(bytes.NewReader(opening), reader), target, smartRelayDirect)
			return
		}
		r.pipeVia(client, reader, target, smartRelayDirect)
		return
	}
	switch choice {
	case chooseProxy:
		if namedHTTPS {
			r.discoverWebAssets(host, true, tunnelPort)
		}
		r.pipeVia(client, reader, target, tunnelPort)
	case chooseDirect:
		r.pipeVia(client, reader, target, smartRelayDirect)
	default:
		r.connectUnknownTCP(client, reader, target, host, addr, namedHTTPS, tunnelPort, scope)
	}
}

// bufferedConn pairs the underlying net.Conn (for deadlines and metadata) with
// the bufio.Reader that already parsed the CONNECT request header.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// pipeVia ведёт соединение по выбранному пути.
func (r *SmartRelay) pipeVia(client net.Conn, buffered io.Reader, target string, tunnelPort int) {
	var (
		up  net.Conn
		err error
	)
	if tunnelPort != smartRelayDirect {
		up, err = r.dialTunnel(r.ctx, target, tunnelPort)
	} else {
		up, err = r.dialDirect(r.ctx, target)
	}
	if err != nil {
		return
	}
	defer up.Close()
	if tunnelPort == smartRelayDirect {
		if host, _, splitErr := net.SplitHostPort(target); splitErr == nil {
			defer r.trackDirectConn(host, up)()
		}
	}
	splice(client, buffered, up)
}

// connectUnknownTCP пробует прямой путь перед тем, как подключить VPN.
func (r *SmartRelay) connectUnknownTCP(client net.Conn, buffered *bufio.Reader, target, host string, addr netip.Addr, namedHTTPS bool, tunnelPort int, scope context.Context) {
	var opening []byte
	var replayable bool
	if namedHTTPS {
		opening, replayable = readSmartClientHello(bufferedConn{Conn: client, r: buffered})
		if len(opening) == 0 {
			r.pipeVia(client, buffered, target, smartRelayDirect)
			return
		}
	} else {
		first := make([]byte, smartFirstReadBudget)
		_ = client.SetReadDeadline(time.Now().Add(smartOpeningReadTimeout))
		n, _ := buffered.Read(first)
		_ = client.SetReadDeadline(time.Time{})
		if n == 0 {
			// Если протокол ждёт первые байты от сервера, оставляем прямой путь.
			r.pipeVia(client, buffered, target, smartRelayDirect)
			return
		}
		opening = first[:n]
	}

	if namedHTTPS && replayable && r.health.healthy() {
		waitCtx, cancel := context.WithTimeout(r.ctx, probeRouteTimeout)
		route := r.decideUnknownHTTPS(waitCtx, host, tunnelPort, scope)
		cancel()
		switch route {
		case chooseDirect:
			r.discoverWebAssets(host, false, tunnelPort)
			r.pipeVia(client, io.MultiReader(bytes.NewReader(opening), buffered), target, smartRelayDirect)
			return
		case chooseProxy:
			r.discoverWebAssets(host, true, tunnelPort)
			r.pipeVia(client, io.MultiReader(bytes.NewReader(opening), buffered), target, tunnelPort)
			return
		}
	}

	r.relaySmartOpening(client, buffered, target, host, addr, namedHTTPS, tunnelPort, opening, verdict.Record{}, scope)
}

func (r *SmartRelay) relaySmartOpening(client net.Conn, buffered *bufio.Reader, target, host string, addr netip.Addr, namedHTTPS bool, tunnelPort int, opening []byte, directRecord verdict.Record, scope context.Context) {
	res := connectSmartTCP(r.ctx, opening,
		func(ctx context.Context) (net.Conn, error) { return r.dialDirect(ctx, target) },
		func(ctx context.Context) (net.Conn, error) { return r.dialTunnel(ctx, target, tunnelPort) },
	)
	if report, ok := raceLinkEvidence(res); report {
		r.health.record(host, ok)
	}
	learnedDirect := directRecord.Source == verdict.SourceLearned && directRecord.Decision == verdict.Direct
	if res.ViaProxy && res.Err == nil && learnedDirect && r.ctx.Err() == nil && scope.Err() == nil {
		r.store.InvalidateDirectInScope(scope, host, addr, directRecord)
		r.markDirty()
		r.recheckInScope(host, scope, true)
	}
	if res.Err != nil {
		return
	}
	defer res.Conn.Close()
	if !res.ViaProxy && !addr.IsValid() && host != "" {
		defer r.trackDirectConn(host, res.Conn)()
	}

	if !learnedDirect && raceTeaches(res) {
		if namedHTTPS && r.health.healthy() {
			r.recheckInScope(host, scope, false)
		} else {
			r.learnInScope(scope, host, addr, res.ViaProxy)
		}
	}
	if namedHTTPS {
		r.discoverWebAssets(host, res.ViaProxy, tunnelPort)
	}

	// У переданного молчащего узла первых байт сервера нет — писать нечего.
	if len(res.Head) > 0 {
		if _, err := client.Write(res.Head); err != nil {
			return
		}
	}
	splice(client, buffered, res.Conn)
}

// learnInScope records a working direct connection. A VPN fallback only requests
// an independent probe, which can confirm that the node is needed.
func (r *SmartRelay) learnInScope(scope context.Context, host string, addr netip.Addr, viaTunnel bool) {
	if !r.health.healthy() {
		return
	}
	if !viaTunnel {
		var learned bool
		if addr.IsValid() {
			learned = r.store.LearnIPInScope(scope, addr, verdict.Direct)
		} else {
			learned = r.store.LearnInScope(scope, host, verdict.Direct)
		}
		if learned {
			r.markDirty()
		}
	}
	if !addr.IsValid() {
		r.recheckInScope(host, scope, true)
	}
}

type smartRelayProbe struct {
	ready    chan struct{}
	route    verdict.Decision
	fallback atomic.Uint32
	scope    context.Context
}

func (p *smartRelayProbe) await(ctx context.Context) smartChoice {
	select {
	case <-p.ready:
		return choiceFor(p.route)
	case <-ctx.Done():
		return choiceFor(verdict.Decision(p.fallback.Load()))
	}
}

// recheckInScope shares one comparison with simultaneous connections to the host.
func (r *SmartRelay) recheckInScope(host string, scope context.Context, background bool) *smartRelayProbe {
	if host == "" || r.probe == nil || scope.Err() != nil {
		return nil
	}
	probe := &smartRelayProbe{ready: make(chan struct{}), scope: scope}
	for {
		active, busy := r.inflight.LoadOrStore(host, probe)
		if !busy {
			break
		}
		existing := active.(*smartRelayProbe)
		if existing.scope == scope {
			return existing
		}
		r.inflight.CompareAndDelete(host, active)
	}
	go func() {
		defer r.inflight.CompareAndDelete(host, probe)
		probeCtx, cancel := context.WithCancel(r.ctx)
		stopScope := context.AfterFunc(scope, cancel)
		defer func() {
			stopScope()
			cancel()
		}()
		var publish sync.Once
		publishRoute := func(d verdict.Decision) {
			publish.Do(func() {
				probe.route = d
				close(probe.ready)
				if d == verdict.Proxy && probeCtx.Err() == nil && scope.Err() == nil {
					r.closeActiveDirect(host)
				}
			})
		}
		obs := &probeObserver{
			ready:      publishRoute,
			fallback:   func(d verdict.Decision) { probe.fallback.Store(uint32(d)) },
			denied:     func() { publishRoute(verdict.Unknown) },
			background: background,
			scope:      scope,
		}
		d := r.probe(probeCtx, host, r.probes, obs)
		if d != verdict.Unknown && probeCtx.Err() == nil && scope.Err() == nil {
			if r.store.LearnInScope(scope, host, d) {
				r.markDirty()
			}
			if d == verdict.Proxy {
				r.closeActiveDirect(host)
			}
		}
		publishRoute(d)
	}()
	return probe
}

func (r *SmartRelay) trackDirectConn(host string, c net.Conn) func() {
	key := verdict.NormalizeHost(host)
	if key == "" || c == nil {
		return func() {}
	}
	r.directMu.Lock()
	if r.activeDirect == nil {
		r.activeDirect = make(map[string]map[net.Conn]struct{})
	}
	set := r.activeDirect[key]
	if set == nil {
		set = make(map[net.Conn]struct{})
		r.activeDirect[key] = set
	}
	set[c] = struct{}{}
	r.directMu.Unlock()
	return func() {
		r.directMu.Lock()
		if set := r.activeDirect[key]; set != nil {
			delete(set, c)
			if len(set) == 0 {
				delete(r.activeDirect, key)
			}
		}
		r.directMu.Unlock()
	}
}

func (r *SmartRelay) closeActiveDirect(host string) {
	key := verdict.NormalizeHost(host)
	if key == "" {
		return
	}
	r.directMu.Lock()
	set := r.activeDirect[key]
	delete(r.activeDirect, key)
	r.directMu.Unlock()
	for c := range set {
		_ = c.Close()
	}
}

// WaitForProxyVerdict reports whether host should now be retried through the
// VPN after an upstream failure on the MITM proxy. If a comparative probe is
// already running (or can be started for an unknown / stale-direct host), it
// waits up to ctx's deadline for the probe to decide.
func (r *SmartRelay) WaitForProxyVerdict(ctx context.Context, host string) bool {
	if r == nil || r.ctx.Err() != nil {
		return false
	}
	key := verdict.NormalizeHost(host)
	if key == "" {
		return false
	}
	if addr, err := netip.ParseAddr(key); err == nil && addr.IsValid() {
		return false
	}
	scope := r.store.ProbeScope()
	rec, known := lookupSmart(r.store, key, netip.Addr{})
	if known && rec.Decision == verdict.Proxy {
		return true
	}
	if known && rec.Source != verdict.SourceLearned {
		// Explicit user/builtin direct rule: never override with a VPN retry.
		return false
	}
	if known && rec.Decision == verdict.Direct && rec.Source == verdict.SourceLearned {
		r.store.InvalidateDirectInScope(scope, key, netip.Addr{}, rec)
		r.markDirty()
	}
	var probe *smartRelayProbe
	if active, ok := r.inflight.Load(key); ok {
		if existing, ok := active.(*smartRelayProbe); ok && existing.scope == scope {
			probe = existing
		}
	}
	if probe == nil && r.health.healthy() {
		probe = r.recheckInScope(key, scope, false)
	}
	if probe == nil {
		rec, known = lookupSmart(r.store, key, netip.Addr{})
		return known && rec.Decision == verdict.Proxy
	}
	if probe.await(ctx) == chooseProxy {
		return true
	}
	rec, known = lookupSmart(r.store, key, netip.Addr{})
	return known && rec.Decision == verdict.Proxy
}

// smartRelayAllowLoopbackForTest lets unit tests race against 127.0.0.1 mock
// listeners; production always bypasses loopback directly.
var smartRelayAllowLoopbackForTest bool

var teredoPrefix = netip.MustParsePrefix("2001::/32")

// isLocalOrNonRoutableAddr reports whether addr is a local, private,
// link-local, multicast, or Teredo address that must never be raced through a
// remote VPN node or counted against directHealth.
func isLocalOrNonRoutableAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	return teredoPrefix.Contains(addr)
}

func (r *SmartRelay) dialDirect(ctx context.Context, target string) (net.Conn, error) {
	d := net.Dialer{Timeout: smartDirectTimeout}
	return d.DialContext(ctx, "tcp", target)
}

func (r *SmartRelay) dialDirectContext() probeDialContext {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		return r.dialDirect(ctx, addr)
	}
}

func (r *SmartRelay) dialTunnelContext(tunnelPort int) probeDialContext {
	if tunnelPort == 0 {
		return nil
	}
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		return r.dialTunnel(ctx, addr, tunnelPort)
	}
}

func (r *SmartRelay) lookupWebAsset(host string) *webAsset {
	if r.webAssets == nil {
		return nil
	}
	return r.webAssets.lookup(host)
}

func (r *SmartRelay) selectWebAssetRoute(ctx context.Context, asset *webAsset, host string, tunnelPort int) smartChoice {
	if asset == nil || r.webAssets == nil {
		return chooseRace
	}
	return asset.forTarget(host).selectRoute(ctx, r.webAssets.ctx, host, r.probes, r.dialDirectContext(), r.dialTunnelContext(tunnelPort))
}

func (r *SmartRelay) discoverWebAssets(host string, viaVPN bool, tunnelPort int) {
	if r.webAssets == nil || host == "" {
		return
	}
	var dial probeDialContext
	if viaVPN {
		dial = r.dialTunnelContext(tunnelPort)
	} else {
		dial = r.dialDirectContext()
	}
	r.webAssets.discover(host, viaVPN, dial, probeBackground)
}

func (r *SmartRelay) decideUnknownHTTPS(ctx context.Context, host string, tunnelPort int, scope context.Context) smartChoice {
	asset := r.lookupWebAsset(host)
	var probe *smartRelayProbe
	if asset == nil {
		probe = r.recheckInScope(host, scope, false)
	}
	if asset == nil && r.webAssets != nil && r.webAssets.hasPending() {
		if probe == nil {
			asset = r.webAssets.wait(ctx, host)
		} else {
			waitCtx, cancelWait := context.WithCancel(ctx)
			assetCh := make(chan *webAsset, 1)
			go func() {
				assetCh <- r.webAssets.wait(waitCtx, host)
			}()
			select {
			case asset = <-assetCh:
				cancelWait()
			case <-probe.ready:
				cancelWait()
				<-assetCh
				return probe.await(ctx)
			case <-probe.scope.Done():
				cancelWait()
				<-assetCh
				return chooseRace
			case <-ctx.Done():
				cancelWait()
				<-assetCh
				return probe.await(ctx)
			}
		}
	}
	if asset != nil {
		if choice := r.selectWebAssetRoute(ctx, asset, host, tunnelPort); choice != chooseRace {
			return choice
		}
	}
	if probe == nil {
		return chooseRace
	}
	return probe.await(ctx)
}

// dialTunnel ходит SOCKS5 в loopback-инбаунд движка — тем же способом, которым
// сегодня ходит MITM (mobile/libbox_filter.go). Адрес передаётся именем, чтобы
// инбаунд увидел домен и применил к нему обычные правила.
func (r *SmartRelay) dialTunnel(ctx context.Context, target string, port int) (net.Conn, error) {
	if port == 0 {
		return nil, errors.New("smart: туннельный инбаунд не поднят")
	}
	dialer, err := socksproxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", port), nil, socksproxy.Direct)
	if err != nil {
		return nil, err
	}
	if cd, ok := dialer.(socksproxy.ContextDialer); ok {
		return cd.DialContext(ctx, "tcp", target)
	}
	return dialer.Dial("tcp", target)
}

// readConnectRequest читает `CONNECT host:port HTTP/1.1` и его заголовки.
//
// Свой разбор, а не net/http: нам нужно ровно одно поле, а http.ReadRequest
// потащил бы за собой тело, таймауты и аллокации на каждое соединение.
//
// Объём заголовочной фазы ограничен smartRelayHeaderBudget: до этого порта
// дотянется любое приложение устройства, а неограниченный ReadString растил бы
// память, пока не истечёт дедлайн.
func readConnectRequest(reader *bufio.Reader) (string, bool, error) {
	line, err := readLineLimited(reader, smartRelayHeaderBudget)
	if err != nil {
		return "", false, err
	}
	parts := strings.Fields(strings.TrimSpace(line))
	if len(parts) < 2 || !strings.EqualFold(parts[0], "CONNECT") {
		return "", false, errors.New("smart: ожидался CONNECT, получено " + strings.TrimSpace(line))
	}
	budget := smartRelayHeaderBudget - len(line)
	useExit := false
	for {
		h, hErr := readLineLimited(reader, budget)
		if hErr != nil {
			return "", false, hErr
		}
		budget -= len(h)
		name, value, ok := strings.Cut(h, ":")
		if ok && strings.EqualFold(name, "Proxy-Authorization") &&
			strings.TrimSpace(value) == smartRelayExitAuthorization {
			useExit = true
		}
		if strings.TrimSpace(h) == "" {
			break
		}
		if budget <= 0 {
			return "", false, errors.New("smart: заголовки CONNECT длиннее допустимого")
		}
	}
	return parts[1], useExit, nil
}

// readLineLimited — ReadString('\n') с потолком. Читает по байту из уже
// буферизованного читателя, так что непрочитанное остаётся в том же буфере и
// достаётся splice.
func readLineLimited(reader *bufio.Reader, limit int) (string, error) {
	if limit <= 0 {
		return "", errors.New("smart: заголовки CONNECT длиннее допустимого")
	}
	var sb strings.Builder
	for i := 0; i < limit; i++ {
		b, err := reader.ReadByte()
		if err != nil {
			return "", err
		}
		sb.WriteByte(b)
		if b == '\n' {
			return sb.String(), nil
		}
	}
	return "", errors.New("smart: строка CONNECT длиннее допустимого")
}

// splice сводит две стороны. Буфер читателя обязателен: в нём уже могут лежать
// байты клиента, вычитанные вместе с заголовком.
func splice(client net.Conn, buffered io.Reader, up net.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(up, buffered)
		if c, ok := up.(*net.TCPConn); ok {
			_ = c.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, up)
	if c, ok := client.(*net.TCPConn); ok {
		_ = c.CloseWrite()
	}
	<-done
}
