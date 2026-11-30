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
}

// SmartRelay — loopback-прокси, в который маршрутные правила отправляют всё,
// о чём вердикта ещё нет.
type SmartRelay struct {
	opts     SmartRelayOptions
	listener net.Listener
	store    *verdict.Store
	health   *directHealth
	probes   *probeGate
	ctx      context.Context
	cancel   context.CancelFunc

	// probe вынесен полем, чтобы тест мог ответить без сети.
	probe func(ctx context.Context, host string, gate *probeGate, publishRoute func(verdict.Decision)) verdict.Decision

	// inflight держит хосты, по которым проба уже идёт. Загрузка страницы
	// открывает десятки соединений к одному имени разом; без этого каждое
	// начало бы свою пробу и одна страница съела бы весь бюджет намордника.
	inflight sync.Map
	learnMu  sync.Mutex
	// Results measured before a user edit cannot restore removed decisions.
	learnGeneration uint64
	persistMu       sync.Mutex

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
		opts:     opts,
		listener: ln,
		store:    store,
		health:   newDirectHealth(nil),
		probes:   newProbeGate(nil),
		ctx:      ctx,
		cancel:   cancel,
		probe:    probeHost,
		dirty:    make(chan struct{}, 1),
		closed:   make(chan struct{}),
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

	host, _, err := net.SplitHostPort(target)
	if err != nil {
		return
	}
	tunnelPort := r.opts.TunnelPort
	if useExit && r.opts.ExitTunnelPort != 0 {
		tunnelPort = r.opts.ExitTunnelPort
	}
	addr, _ := netip.ParseAddr(host)

	rec, known := lookupSmart(r.store, host, addr)
	switch choiceFrom(rec, known) {
	case chooseProxy:
		r.pipeVia(client, reader, target, tunnelPort)
	case chooseDirect:
		r.pipeVia(client, reader, target, smartRelayDirect)
	default:
		r.connectUnknownTCP(client, reader, target, host, tunnelPort)
	}
}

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
	splice(client, buffered, up)
}

// connectUnknownTCP пробует прямой путь перед тем, как подключить VPN.
func (r *SmartRelay) connectUnknownTCP(client net.Conn, buffered *bufio.Reader, target, host string, tunnelPort int) {
	r.learnMu.Lock()
	generation := r.learnGeneration
	r.learnMu.Unlock()
	first := make([]byte, smartFirstReadBudget)
	_ = client.SetReadDeadline(time.Now().Add(smartOpeningReadTimeout))
	n, _ := buffered.Read(first)
	_ = client.SetReadDeadline(time.Time{})
	if n == 0 {
		// Если протокол ждёт первые байты от сервера, оставляем прямой путь.
		r.pipeVia(client, buffered, target, smartRelayDirect)
		return
	}

	_, port, _ := net.SplitHostPort(target)
	addr, _ := netip.ParseAddr(host)
	namedHTTPS := port == "443" && !addr.IsValid()
	opening := first[:n]
	if namedHTTPS && isTLSClientHello(opening) && r.health.healthy() {
		if probe := r.recheckAsync(host); probe != nil {
			select {
			case <-probe.ready:
				switch choiceFor(probe.route) {
				case chooseDirect:
					r.pipeVia(client, io.MultiReader(bytes.NewReader(opening), buffered), target, smartRelayDirect)
					return
				case chooseProxy:
					r.pipeVia(client, io.MultiReader(bytes.NewReader(opening), buffered), target, tunnelPort)
					return
				}
			case <-r.ctx.Done():
				return
			}
		}
	}

	res := connectSmartTCP(r.ctx, opening,
		func(ctx context.Context) (net.Conn, error) { return r.dialDirect(ctx, target) },
		func(ctx context.Context) (net.Conn, error) { return r.dialTunnel(ctx, target, tunnelPort) },
	)
	if report, ok := raceLinkEvidence(res); report {
		r.health.record(host, ok)
	}
	if res.Err != nil {
		return
	}
	defer res.Conn.Close()

	if raceTeaches(res) {
		r.learnMu.Lock()
		if generation == r.learnGeneration {
			if namedHTTPS && r.health.healthy() {
				r.recheckLocked(host)
			} else {
				r.learn(host, res.ViaProxy)
			}
		}
		r.learnMu.Unlock()
	}

	// У переданного молчащего узла первых байт сервера нет — писать нечего.
	if len(res.Head) > 0 {
		if _, err := client.Write(res.Head); err != nil {
			return
		}
	}
	splice(client, buffered, res.Conn)
}

func isTLSClientHello(opening []byte) bool {
	return len(opening) >= 6 && opening[0] == 22 && opening[1] == 3 && opening[5] == 1
}

// learn records a working direct connection. A VPN fallback only requests
// an independent probe, which can confirm that the node is needed.
// The caller holds learnMu.
func (r *SmartRelay) learn(host string, viaTunnel bool) {
	if !r.health.healthy() {
		return
	}
	addr, _ := netip.ParseAddr(host)
	if !viaTunnel {
		if addr.IsValid() {
			r.store.LearnIP(addr, verdict.Direct)
		} else {
			r.store.Learn(host, verdict.Direct)
		}
		r.markDirty()
	}
	if !addr.IsValid() {
		r.recheckLocked(host)
	}
}

type smartRelayProbe struct {
	ready chan struct{}
	route verdict.Decision
}

func (r *SmartRelay) recheckAsync(host string) *smartRelayProbe {
	r.learnMu.Lock()
	defer r.learnMu.Unlock()
	return r.recheckLocked(host)
}

// recheckLocked shares one comparison with simultaneous connections to the host.
func (r *SmartRelay) recheckLocked(host string) *smartRelayProbe {
	if host == "" || r.probe == nil {
		return nil
	}
	probe := &smartRelayProbe{ready: make(chan struct{})}
	if active, busy := r.inflight.LoadOrStore(host, probe); busy {
		return active.(*smartRelayProbe)
	}
	generation := r.learnGeneration
	go func() {
		defer r.inflight.Delete(host)
		var publish sync.Once
		publishRoute := func(d verdict.Decision) {
			publish.Do(func() {
				probe.route = d
				close(probe.ready)
			})
		}
		d := r.probe(r.ctx, host, r.probes, publishRoute)
		if d != verdict.Unknown && r.ctx.Err() == nil {
			r.learnMu.Lock()
			if generation == r.learnGeneration {
				r.store.Learn(host, d)
				r.markDirty()
			}
			r.learnMu.Unlock()
		}
		publishRoute(d)
	}()
	return probe
}

func (r *SmartRelay) dialDirect(ctx context.Context, target string) (net.Conn, error) {
	d := net.Dialer{Timeout: smartDirectTimeout}
	return d.DialContext(ctx, "tcp", target)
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
