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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/gvisor/pkg/tcpip/stack"
	"github.com/sagernet/gvisor/pkg/tcpip/transport/tcp"
	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	sblog "github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/bufio"
	singjson "github.com/sagernet/sing/common/json"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"

	"resultproxy-wails/internal/logger"
	"resultproxy-wails/internal/system/processtree"
	"resultproxy-wails/internal/verdict"
)


// isTunIPv6Error reports whether a tunnel start failed specifically because the
// Wintun adapter would not take an IPv6 address ("configure tun interface: set
// ipv6 address: ..."). This is NOT the same class as a wedged adapter: no amount
// of device removal fixes it and a retry with the same config reproduces it
// exactly, so the only remedy is to rebuild the config without IPv6
// (EngineConfig.TunDisableIPv6).
//
// Deliberately narrow — "set ipv4 address" failures of the identical shape must
// not match, because dropping IPv6 cannot fix them and would only hide the real
// cause behind a silently degraded tunnel.
func isTunIPv6Error(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "set ipv6 address")
}

// tunAdapterUnavailableReason is what the user is told when Windows never
// starts the Wintun adapter. It replaces the raw errno — "The system cannot find
// the file specified." / "Element not found." — which named neither the thing
// that failed nor anything the user could act on. The raw text is still carried
// in ConnectResultDTO.Message for support.
const tunAdapterUnavailableReason = "Windows создала сетевое устройство Wintun, но не запустила его — драйвер к устройству так и не привязался. " +
	"Проверьте, что не отключены службы «Служба настройки сети» (NetSetupSvc), «Установка устройств» (DeviceInstall) и " +
	"«Диспетчер установки устройств» (DsmSvc), и что антивирус не блокирует установку драйверов."

// isTunAdapterUnavailableError reports whether the tunnel failed because Windows
// registered the Wintun device node but never bound a driver to it — the adapter
// is created and then never becomes usable.
//
// Two texts describe one failure, depending on whether a previous attempt left
// its half-built node behind:
//
//   - Nothing left over: wintun.CreateAdapter builds a node, waits for the device
//     object, gives up. sing-tun returns that errno BARE (tun_windows.go:43
//     "return nil, err"), so the message is "configure tun interface: The system
//     cannot find the file specified." with no label of its own.
//   - Node left over as CM_PROB_PHANTOM: CreateAdapter reports ErrExist,
//     OpenAdapter cannot open a non-present device, and sing-tun returns
//     E.Errors(create adapter: …, open existing adapter: …) — rendered as a
//     parenthesised group.
//
// The bare form is the awkward one: it has no marker, so the only thing telling
// it apart from the labelled failures deeper in configure() ("set ipv4 address:",
// "set ipv6 address:", "set ipv4 options:", …) is that the errno sits directly
// behind "configure tun interface: ". Matching on that position rather than on
// the errno text alone is what keeps those out — they can carry the same errno.
func isTunAdapterUnavailableError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	const marker = "configure tun interface: "
	idx := strings.Index(lower, marker)
	if idx < 0 {
		return false
	}
	if strings.Contains(lower, "open existing adapter") {
		return true
	}
	return strings.HasPrefix(lower[idx+len(marker):], "the system cannot find the file specified")
}

const tunAdapterBusyReason = "TUN-адаптер всё ещё занят прежним сеансом ResultV, который не завершается. " +
	"Если повторное подключение не поможет, перезагрузите компьютер — именно «Перезагрузка»: " +
	"«Завершение работы» при быстром запуске Windows это состояние не сбрасывает."

// isTunAdapterBusyError reports whether Wintun refused to create the adapter
// because a live process still owns one with the same GUID. Wintun returns the
// HRESULT 0x800700B7, which errors.Is does not take for os.ErrExist, so sing-tun
// passes it on bare instead of trying OpenAdapter.
func isTunAdapterBusyError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	const marker = "configure tun interface: "
	idx := strings.Index(lower, marker)
	if idx < 0 {
		return false
	}
	return strings.HasPrefix(lower[idx+len(marker):], "cannot create a file when that file already exists")
}

func ClassifyEngineStartError(mode ProxyMode, err error) (tunnelFailed bool, reason string, errorCode string) {
	if err == nil {
		return false, "", ""
	}
	msg := err.Error()
	if errors.Is(err, errXrayCertificatePinCheck) {
		return false, extractErrorReason(msg), connectErrorTLSCertificatePin
	}
	lower := strings.ToLower(msg)
	// "set ipv6 address: Element not found" comes from sing-tun on hosts where
	// the IPv6 stack is disabled. It superficially matches "configure tun
	// interface" but isn't a privileges problem — surface it as its own code
	// so the UI doesn't send the user on a futile run-as-admin loop and so
	// callers (BuildTunnelModeConfig) can retry with IPv4-only.
	if mode == ProxyModeTunnel &&
		strings.Contains(lower, "set ipv6 address") {
		return true, extractErrorReason(msg), "tun_ipv6_unavailable"
	}
	// Must precede the tun_privileges branch below: that one matches the bare
	// substring "configure tun interface" and would otherwise swallow this class
	// whole, sending an already-elevated user through a restart-as-admin loop
	// that cannot possibly help.
	if mode == ProxyModeTunnel && isTunAdapterUnavailableError(err) {
		return true, tunAdapterUnavailableReason, ConnectErrorTunAdapter
	}
	if mode == ProxyModeTunnel && isTunAdapterBusyError(err) {
		return true, tunAdapterBusyReason, ConnectErrorTunBusy
	}
	if mode == ProxyModeTunnel &&
		(strings.Contains(lower, "configure tun interface") ||
			strings.Contains(lower, "inbound/tun") ||
			strings.Contains(lower, "access is denied")) {
		return true, extractErrorReason(msg), ConnectErrorTunPrivileges
	}
	if strings.Contains(lower, "dns") {
		return false, extractErrorReason(msg), "dns_error"
	}
	if strings.Contains(lower, "route") || strings.Contains(lower, "outbound") || strings.Contains(lower, "endpoint") {
		return false, extractErrorReason(msg), "route_error"
	}
	if strings.Contains(lower, "handshake") || strings.Contains(lower, "tls") || strings.Contains(lower, "quic") {
		return false, extractErrorReason(msg), "handshake_error"
	}
	return false, extractErrorReason(msg), ConnectErrorEngineStart
}

func extractErrorReason(msg string) string {
	if group, ok := trailingMultiErrorGroup(msg); ok {
		return group
	}
	if idx := strings.LastIndex(msg, ": "); idx >= 0 && idx+2 < len(msg) {
		return msg[idx+2:]
	}
	return msg
}

// trailingMultiErrorGroup returns the contents of the parenthesised group that a
// sing multiError renders itself as — "(" + causes joined by " | " + ")" — when
// the message ends in one.
//
// Without this, extractErrorReason's cut on the last ": " keeps only the tail of
// the LAST cause and leaves the group's closing paren dangling, which is how the
// field report read "Element not found.))": the first cause — the one naming what
// CreateAdapter actually returned — never reached the log at all.
//
// Requiring " | " inside the group is what keeps ordinary messages that merely
// end in ")" on the plain path.
func trailingMultiErrorGroup(msg string) (string, bool) {
	if !strings.HasSuffix(msg, ")") {
		return "", false
	}
	depth := 0
	for i := len(msg) - 1; i >= 0; i-- {
		switch msg[i] {
		case ')':
			depth++
		case '(':
			depth--
			if depth == 0 {
				inner := msg[i+1 : len(msg)-1]
				if !strings.Contains(inner, " | ") {
					return "", false
				}
				return inner, true
			}
		}
	}
	return "", false
}



type SingBoxEngine struct {
	mu         sync.Mutex
	running    atomic.Bool
	log        *logger.Logger
	cancel     context.CancelFunc
	configPath string
	instance   *box.Box

	// pendingClose is closed when the PREVIOUS instance's Close() actually
	// returns, which can be long after we stopped waiting for it. Until then
	// that instance still holds the bbolt lock on the cache file, so starting a
	// new one on top of it is guaranteed to fail — see awaitPendingClose.
	pendingClose <-chan struct{}
	pendingSince time.Time

	// boxCtx is the context box.New was given, kept because the core registers
	// its services in it — closeTrackedConnections needs the connection manager
	// out of there while shutting down.
	boxCtx context.Context

	// coreLog is the diagnostic sink for this instance's core output, open only
	// when RESULTV_SINGBOX_LOG_LEVEL raised the level. Held here because the
	// file has to be closed when the instance goes away, and the log writer the
	// core holds is not ours to reach afterwards.
	coreLog *coreLogFile

	// savedCfg / savedCtx are the original Start args, kept so ApplyAppWhitelist
	// can rebuild the sing-box config in-place without reconstructing the
	// caller's intent. They are only meaningful while running.
	savedCfg EngineConfig
	savedCtx context.Context

	verifiedTLSKey []byte

	lastConfigJSON string
	bootTimingsMu  sync.Mutex
	bootTimings    string

	uploadBytes   atomic.Int64
	downloadBytes atomic.Int64

	// The dashboard and health watchdog read the bytes carried by the VPN node.
	proxyUploadBytes   atomic.Int64
	proxyDownloadBytes atomic.Int64
}


type singBoxLogWriter struct {
	log *logger.Logger
	// redact holds server identifiers (domain + resolved IP) that must never
	// surface in logs for subscription servers — sing-box errors like
	// "lookup <domain>: ..." or "open connection ... using outbound" would
	// otherwise leak the provider's backend address. Empty for manual servers.
	redact []string
	// core is the diagnostic sink, non-nil only when RESULTV_SINGBOX_LOG_LEVEL
	// asked for more than errors. See coreLogFile for why the visible log
	// cannot be that sink.
	core *coreLogFile
}

// coreLogFile writes the core's own voice to a file under diag/.
//
// RESULTV_SINGBOX_LOG_LEVEL (see singBoxLogLevel) raises the level the core
// logs AT, but on its own it changes nothing observable: WriteMessage drops
// everything below Warn before it reaches the user's log, and that log is a
// 500-entry ring — at "debug" the core fills it in a couple of seconds and the
// session's own events scroll out. So the raised level went into a sink that
// discarded it, which is exactly the state this type exists to fix: the
// questions that need the core's voice (does the WireGuard handshake retry,
// does the peer endpoint resolve, does the bind get rebuilt under us) are
// answered by lines at debug and trace.
//
// The visible log keeps its old contract — Warn and Error only. Everything
// else goes to the file and nowhere near the UI.
type coreLogFile struct {
	mu   sync.Mutex
	file *os.File
}

// newCoreLogFile opens the sink, or returns nil when the level was not raised.
// A nil *coreLogFile is usable: write and Close are no-ops on it, so the
// caller never branches.
func newCoreLogFile(level string) *coreLogFile {
	if level == "" || level == "error" {
		return nil
	}
	dir := filepath.Join(resultProxyDataDir(), "diag")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	path := filepath.Join(dir, fmt.Sprintf("core-%s.log", time.Now().Format("20060102-150405")))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	c := &coreLogFile{file: file}
	c.writeLine(fmt.Sprintf("=== ResultV core log, level=%s, started %s ===",
		level, time.Now().Format("2006-01-02 15:04:05")))
	return c
}

func (c *coreLogFile) write(level sblog.Level, message string) {
	if c == nil {
		return
	}
	// Secrets are stripped here too. The whole point of this file is to be sent
	// to someone, and a failed WireGuard setup dumps the entire ipcConf —
	// private key included — into one error string.
	//
	// The server's address is deliberately NOT redacted: a WireGuard handshake
	// is diagnosed by which endpoint the initiation went to, and a file that
	// hides it cannot answer the question it was opened for. This file stays on
	// disk until the user sends it, unlike the visible log.
	c.writeLine(fmt.Sprintf("[%s] %s", sblog.FormatLevel(level), redactEngineSecrets(message)))
}

func (c *coreLogFile) writeLine(line string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		return
	}
	_, _ = c.file.WriteString(time.Now().Format("15:04:05.000") + " " + line + "\n")
}

// Path reports where the sink is writing, for the one line the user does see.
func (c *coreLogFile) Path() string {
	if c == nil || c.file == nil {
		return ""
	}
	return c.file.Name()
}

func (c *coreLogFile) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		return
	}
	_ = c.file.Close()
	c.file = nil
}

// newSingBoxLogWriter builds a log writer that hides the server's domain/IP when
// the active proxy comes from a subscription. Manual servers keep full detail —
// the user owns them and the address is already visible in the UI.
func newSingBoxLogWriter(log *logger.Logger, proxy ProxyConfig, core *coreLogFile) *singBoxLogWriter {
	w := &singBoxLogWriter{log: log, core: core}
	if proxy.SubscriptionURL == "" {
		return w
	}
	toks := []string{proxy.IP, proxy.ResolvedIP}
	toks = append(toks, proxy.ResolvedIPs...)
	for _, tok := range toks {
		tok = strings.TrimSpace(tok)
		if tok != "" {
			w.redact = append(w.redact, tok)
		}
	}
	return w
}

func (w *singBoxLogWriter) redactServer(msg string) string {
	for _, tok := range w.redact {
		if strings.Contains(msg, tok) {
			msg = strings.ReplaceAll(msg, tok, "<сервер>")
		}
	}
	return msg
}

var ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// engineSecretRE matches the UAPI-style "key=value" pairs that carry secret
// material. sing-box-extended reports IpcSet failures by dumping the entire
// ipcConf into the error text (transport/wireguard/endpoint.go), so a single
// failed WireGuard/AmneziaWG setup would otherwise write the private key —
// and the AWG 3.0 header-protection key — straight into the user-visible log.
// public_key is deliberately absent: it is not secret and keeps the dump
// diagnosable.
var engineSecretRE = regexp.MustCompile(`(?i)\b(private_key|pre_shared_key|preshared_key|header_protection_key)=\S*`)

func redactEngineSecrets(msg string) string {
	if !strings.Contains(msg, "_key=") {
		return msg
	}
	return engineSecretRE.ReplaceAllString(msg, "$1=<скрыто>")
}

func (w *singBoxLogWriter) WriteMessage(level sblog.Level, message string) {
	// The file sink sees everything, before any filter: the lines this function
	// drops next are precisely the ones worth having when the core is the only
	// witness left.
	w.core.write(level, message)

	if level > sblog.LevelWarn {
		return
	}

	// Fast filter on the raw message first — strings.Contains is cheap and
	// dropped messages dominate during connection storms, so we avoid the
	// regex + ToLower allocation entirely for them.
	lowerRaw := strings.ToLower(message)
	if strings.Contains(lowerRaw, "dns: exchange failed") ||
		strings.Contains(lowerRaw, "process dns packet") {
		return
	}
	if strings.Contains(lowerRaw, "outbound/direct") &&
		(strings.Contains(lowerRaw, "i/o timeout") ||
			strings.Contains(lowerRaw, "connectex") ||
			strings.Contains(lowerRaw, "actively refused")) {
		return
	}
	// probe-in is our own loopback inbound (see BuildTunnelModeConfig): the only client
	// is the kill-switch watchdog, whose http.Client hangs up at its 4s timeout
	// and closes the body without draining it. sing-box then fails the write
	// back and reports WSAECONNABORTED / "http2: response body closed" at ERROR.
	// The probe's verdict is already logged by the watchdog itself
	// ("[KILL SWITCH] Проба не прошла"), so this half is pure self-inflicted
	// wreckage — it told the user an error had occurred every time a health
	// check ran slow.
	if strings.Contains(lowerRaw, "[probe-in]") {
		return
	}
	// A peer that resets an idle session instead of closing it — Google does
	// this constantly, and a phone hotspot's NAT adds more. Windows renders
	// ECONNRESET as "forcibly closed by the remote host". The transfer already
	// completed; the reset is bookkeeping, and at ERROR level it drowned the
	// log. Scoped to the copy-loop's own wording so a reset reported by any
	// other stage still surfaces.
	if strings.Contains(lowerRaw, "connection download closed") ||
		strings.Contains(lowerRaw, "connection upload closed") {
		if strings.Contains(lowerRaw, "forcibly closed by the remote host") ||
			strings.Contains(lowerRaw, "connection reset by peer") {
			return
		}
	}

	// Only strip ANSI escapes when actually present.
	clean := message
	if strings.IndexByte(message, '\x1b') >= 0 {
		clean = ansiEscapeRE.ReplaceAllString(message, "")
	}

	msg := "[SING-BOX] " + redactEngineSecrets(w.redactServer(clean))
	if level <= sblog.LevelError {
		w.log.Error(msg)
	} else if level == sblog.LevelWarn {
		w.log.Warning(msg)
	}
}



var _ adapter.ConnectionTracker = (*trafficTracker)(nil)

type trafficTracker struct {
	upload        *atomic.Int64
	download      *atomic.Int64
	proxyUpload   *atomic.Int64
	proxyDownload *atomic.Int64
	log           *logger.Logger
	server        string
	protocol      string
	mode          ProxyMode
	logged        sync.Map
	count         atomic.Int32
	rotateMu      sync.Mutex
	isSub         bool
	webAssets     *smartWebAssets
}

// loggedRotateThreshold is how many unique host→outbound pairs we remember
// before clearing the dedup map. Without rotation the map grew unbounded
// over multi-hour sessions (every new domain a browser hits added an entry),
// adding measurable latency to sing-box's connection hot path. With rotation
// we keep at most ~threshold entries in flight; the cost is that a host
// already seen but rotated out will produce a fresh "connected" log line —
// acceptable trade-off, and arguably useful for diagnosing long sessions.
const loggedRotateThreshold = 1000

type trackedConn struct {
	net.Conn
	host     string
	dest     string
	server   string
	protocol string
	mode     ProxyMode
	log      *logger.Logger
	start    time.Time
	up       atomic.Int64
	down     atomic.Int64
	closed   atomic.Bool
	isSub    bool
}

func (c *trackedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.up.Add(int64(n))
	}
	return n, err
}

func (c *trackedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.down.Add(int64(n))
	}
	return n, err
}

func (c *trackedConn) Close() error {
	if c.closed.Swap(true) {
		return c.Conn.Close()
	}
	err := c.Conn.Close()
	up := c.up.Load()
	down := c.down.Load()
	ageMs := time.Since(c.start).Milliseconds()
	viaStr := fmt.Sprintf(" | via %s", c.server)
	if c.isSub {
		viaStr = ""
	}

	if down == 0 && up < 512 && ageMs < 1200 {
		msg := fmt.Sprintf("[CONN] %s -> %s%s | protocol=%s mode=%s | status: closed_early age=%dms", c.host, c.dest, viaStr, c.protocol, c.mode, ageMs)
		c.log.LogWithSource(msg, logger.TypeWarning, c.host, "", c.host)
		return err
	}
	msg := fmt.Sprintf("[CONN] %s -> %s%s | status: closed", c.host, c.dest, viaStr)
	c.log.LogWithSource(msg, logger.TypeInfo, c.host, "", c.host)
	return err
}


func NewSingBoxEngine(log *logger.Logger) *SingBoxEngine {
	return &SingBoxEngine{log: log}
}


func (e *SingBoxEngine) Start(ctx context.Context, cfg EngineConfig) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.running.Load() {
		return fmt.Errorf("engine already running")
	}

	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = resultProxyDataDir()
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("data directory: %w", err)
	}

	prepCtx := cfg.ConnectCtx
	if prepCtx == nil {
		prepCtx = ctx
	}
	if err := awaitPendingClose(prepCtx, e.pendingClose, e.pendingSince, pendingCloseCeiling, e.log); err != nil {
		return err
	}
	e.pendingClose = nil

	if err := e.bootLocked(ctx, cfg, true); err != nil {
		return err
	}

	e.savedCfg = cfg
	e.savedCtx = ctx
	e.running.Store(true)

	if cfg.Proxy.SubscriptionURL != "" {
		e.log.Success(fmt.Sprintf("[SING-BOX] Конфигурация готова (%s)", cfg.Mode))
	} else {
		e.log.Success(fmt.Sprintf("[SING-BOX] Конфигурация готова (%s → %s:%d)",
			cfg.Mode, cfg.Proxy.IP, cfg.Proxy.Port))
	}
	return nil
}

// bootLocked builds the sing-box config from cfg, parses it, and starts a fresh
// instance. Caller must hold e.mu. Stores instance/cancel/configPath in the
// engine on success. Used by both Start (initial boot) and ApplyAppWhitelist
// (in-place reload). When announceMode is true an info line about the chosen
// mode is logged — silenced during reload to avoid noise.
func (e *SingBoxEngine) bootLocked(ctx context.Context, cfg EngineConfig, announceMode bool) error {
	tBuild := time.Now()
	var sbConfig SingBoxConfig
	var buildErr error
	switch cfg.Mode {
	case ProxyModeTunnel:
		sbConfig, buildErr = BuildTunnelModeConfig(cfg)
		if announceMode {
			e.log.Info("[SING-BOX] Режим: Туннелирование (TUN)")
		}
	default:
		sbConfig, buildErr = BuildProxyModeConfig(cfg)
		if announceMode {
			e.log.Info("[SING-BOX] Режим: Системный прокси (mixed)")
		}
	}
	if buildErr != nil {
		return fmt.Errorf("sing-box config: %w", buildErr)
	}
	buildDur := time.Since(tBuild)

	// A routing-only reload uses the key already verified for this session.
	tCertPin := time.Now()
	var verifiedKey []byte
	if !announceMode {
		verifiedKey = e.verifiedTLSKey
	}
	prepCtx := cfg.ConnectCtx
	if prepCtx == nil {
		prepCtx = ctx
	}
	verifiedKey, err := prepareXrayCertificatePin(prepCtx, cfg.Proxy, &sbConfig, verifiedKey)
	if err != nil {
		return err
	}
	certPinDur := time.Since(tCertPin)

	tJSON := time.Now()
	configJSON, err := json.Marshal(sbConfig)
	if err != nil {
		return fmt.Errorf("marshaling sing-box config: %w", err)
	}

	tmpDir := os.TempDir()
	configPath := filepath.Join(tmpDir, "resultproxy-singbox.json")
	diagnosticJSON := configJSON
	if cfg.Socks5Exit != nil {
		diagnosticJSON, err = marshalDiagnosticConfig(sbConfig)
		if err != nil {
			return fmt.Errorf("marshaling diagnostic config: %w", err)
		}
	}
	// Write the diagnostic copy asynchronously so disk I/O and pretty-printing
	// stay off the connect critical path; GetConfigJSON() serves lastConfigJSON
	// immediately from memory.
	diagCopy := append([]byte(nil), diagnosticJSON...)
	go func(path string, payload []byte) {
		_ = os.WriteFile(path, payload, 0o600)
	}(configPath, diagCopy)
	marshalDur := time.Since(tJSON)

	boxCtx, cancel := context.WithCancel(ctx)
	// The verdict store has to reach the smart outbound, and the outbound is
	// built by the core out of JSON — so it cannot be handed over as an option.
	// The service context is the core's own answer to exactly this, and it is how
	// every built-in outbound reaches the managers it needs.
	if cfg.Verdicts != nil {
		boxCtx = service.ContextWith[*verdict.Store](boxCtx, cfg.Verdicts)
	}
	tracker := &trafficTracker{
		upload:        &e.uploadBytes,
		download:      &e.downloadBytes,
		proxyUpload:   &e.proxyUploadBytes,
		proxyDownload: &e.proxyDownloadBytes,
		log:           e.log,
		server:        fmt.Sprintf("%s:%d", cfg.Proxy.IP, cfg.Proxy.Port),
		protocol:      strings.ToLower(strings.TrimSpace(cfg.Proxy.Type)),
		mode:          cfg.Mode,
		isSub:         cfg.Proxy.SubscriptionURL != "",
	}
	if cfg.Mode == ProxyModeTunnel && cfg.RoutingMode == ModeSmart {
		tracker.webAssets = newSmartWebAssets(boxCtx)
		boxCtx = service.ContextWith[*smartWebAssets](boxCtx, tracker.webAssets)
	}
	// The tracker has to exist before the core does: the smart outbound books
	// its own traffic once it has chosen a path, and it is constructed during
	// box.New. AppendTracker below still installs it the usual way.
	boxCtx = service.ContextWith[*trafficTracker](boxCtx, tracker)
	// Whether this node carries UDP decides what the smart outbound does with
	// HTTP/3 (see decideSmartUDP). Registered as a closure, not a value: the
	// verdict is written a few seconds after connect by startUDPRelayProbe, so
	// anything sampled here would be "not measured" for the whole session.
	boxCtx = service.ContextWith[nodeUDPCheck](boxCtx, nodeUDPCheckFor(cfg.Proxy))
	// The app lists reach the core through the process lookup, and on Windows
	// the same platform hook also installs the filtered default-interface
	// monitor (skipping Radmin VPN and other virtual LAN adapters).
	var resolver *familyResolver
	if lists := newAppLists(cfg.forRoutingMode().directApps(), appFamilyVPNList(cfg)).withSocks(socks5ExitApps(cfg)); !lists.empty() {
		resolver = newFamilyResolver(lists, processtree.Default())
	}
	if resolver != nil || useFilteredDefaultInterfaceMonitor() {
		boxCtx = service.ContextWith[adapter.PlatformInterface](boxCtx, newFamilyPlatform(resolver))
	}
	boxCtx = extendedBoxContext(boxCtx)

	tUnmarshal := time.Now()
	var options option.Options
	if err := singjson.UnmarshalContext(boxCtx, configJSON, &options); err != nil {
		cancel()
		return fmt.Errorf("parsing options: %w", err)
	}
	unmarshalDur := time.Since(tUnmarshal)

	// Opened before the core exists so the very first lines — the ones a failed
	// start produces — are already being captured. Nil unless the level was
	// raised, and every method tolerates nil.
	coreLog := newCoreLogFile(singBoxLogLevel())
	if path := coreLog.Path(); path != "" {
		e.log.Info(fmt.Sprintf("[SING-BOX] Подробный лог ядра пишется в %s", path))
	}

	tNew := time.Now()
	instance, err := box.New(box.Options{
		Context:           boxCtx,
		Options:           options,
		PlatformLogWriter: newSingBoxLogWriter(e.log, cfg.Proxy, coreLog),
	})
	if err != nil {
		cancel()
		coreLog.Close()
		return fmt.Errorf("creating sing-box instance: %w", err)
	}
	boxNewDur := time.Since(tNew)

	if announceMode {
		// Counters reset on first start; preserved across reloads.
		e.uploadBytes.Store(0)
		e.downloadBytes.Store(0)
		e.proxyUploadBytes.Store(0)
		e.proxyDownloadBytes.Store(0)
	}

	instance.Router().AppendTracker(tracker)

	if cfg.Verdicts != nil {
		cfg.Verdicts.SetEgress(smartEgressKey(cfg))
	}
	tBoxStart := time.Now()
	if err := instance.Start(); err != nil {
		// Start can partially bring up the TUN inbound (Wintun adapter + WFP
		// filters for strict_route) before failing. Releasing it here lets the
		// caller's retry get a clean slate: cancel() unwinds goroutines but not
		// the OS-level adapter/filters, which would otherwise linger and make the
		// next CreateAdapter fail with "configure tun interface / access denied".
		// Keep the handle even though this instance never became ours: a start
		// that failed late still opened the cache file, and the next attempt has
		// to wait for that to be released.
		e.pendingClose = closeInstanceBounded(instance, boxCtx, cancel, singBoxCloseCeiling, e.log)
		e.pendingSince = time.Now()
		closeCoreLogAfter(coreLog, e.pendingClose)
		return fmt.Errorf("starting sing-box: %w", err)
	}
	boxStartDur := time.Since(tBoxStart)
	e.setBootTimings(fmt.Sprintf("build=%dms certPin=%dms marshal=%dms unmarshal=%dms boxNew=%dms boxStart=%dms",
		buildDur.Milliseconds(), certPinDur.Milliseconds(), marshalDur.Milliseconds(),
		unmarshalDur.Milliseconds(), boxNewDur.Milliseconds(), boxStartDur.Milliseconds()))

	if knobs := awg31KnobsFor(cfg.Proxy); !knobs.empty() {
		e.log.Info("[PROXY] AmneziaWG 3.1: " + knobs.describe())
	}

	// While the diagnostic log is open, sample the WireGuard device counters:
	// a tunnel that goes quiet logs nothing at all otherwise, and tx/rx say
	// immediately whether our packets are leaving and whether anything comes
	// back. Costs nothing in an ordinary session — coreLog is nil there.
	startWGStatsSampler(boxCtx, boxCtx, coreLog)
	watchConfiguredDNS(boxCtx, cfg, e.log)
	startWGSessionTrace(boxCtx, e.log)

	updateInboundPortValue.Store(int64(inboundPort(sbConfig, updateInboundTag)))
	e.configPath = configPath
	e.lastConfigJSON = string(diagnosticJSON)
	e.instance = instance
	e.cancel = cancel
	e.boxCtx = boxCtx
	e.coreLog = coreLog
	e.verifiedTLSKey = verifiedKey
	return nil
}

func (e *SingBoxEngine) setBootTimings(s string) {
	e.bootTimingsMu.Lock()
	e.bootTimings = s
	e.bootTimingsMu.Unlock()
}

// TakeBootTimings returns and clears the per-step breakdown of the last bootLocked.
func (e *SingBoxEngine) TakeBootTimings() string {
	e.bootTimingsMu.Lock()
	out := e.bootTimings
	e.bootTimings = ""
	e.bootTimingsMu.Unlock()
	return out
}

// DialWireGuard dials through the live session's WireGuard endpoint directly,
// past the route rules, so a measurement cannot be sent direct by Smart mode.
func (e *SingBoxEngine) DialWireGuard(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	e.mu.Lock()
	boxCtx := e.boxCtx
	e.mu.Unlock()
	if boxCtx == nil {
		return nil, errors.New("engine is not running")
	}
	endpoint, err := wgEndpointFrom(boxCtx)
	if err != nil {
		return nil, err
	}
	return endpoint.DialContext(ctx, network, destination)
}

// closeTrackedConnections closes every connection the core is tracking, before
// the core itself starts shutting down.
//
// This is what keeps a WireGuard or AmneziaWG disconnect from hanging. Goroutine
// dumps taken on 14.09.2026 show the whole teardown stopped in one place:
// box.Close → endpoint manager → the WireGuard endpoint → its gVisor stack →
// Stack.Wait → tcp.Endpoint.Wait, parked on a HUp event. Those TCP endpoints
// are the far ends of live proxied connections, and the connection manager that
// owns them is SIX entries further down box.Close's list — so the endpoint waits
// for something only a later step could do, and the wait is unbounded. Two
// minutes was the longest measured; the instance holds the cache-file lock for
// all of it, which is why the next connect used to fail as well.
//
// Closing the near side is enough: connectionCopy sees the error and closes the
// far side with it, so the gVisor endpoint gets its HUp and Wait returns. The
// core closing the same manager again later is a no-op — the list is empty.
func closeTrackedConnections(boxCtx context.Context, log *logger.Logger) {
	if boxCtx == nil {
		return
	}
	manager := service.FromContext[adapter.ConnectionManager](boxCtx)
	if manager == nil {
		return
	}
	if log != nil {
		if count := manager.Count(); count > 0 {
			log.Info(fmt.Sprintf("[SING-BOX] Закрываем %d соединений перед остановкой", count))
		}
	}
	manager.CloseAll()
}

// abortWGStackWhileClosing keeps aborting every endpoint on the WireGuard
// gVisor stack until stop is called, including dials that arrive after
// Stack.Close has taken its snapshot.
func abortWGStackWhileClosing(boxCtx context.Context) (stop func()) {
	s := wgGVisorStack(boxCtx)
	if s == nil {
		return func() {}
	}
	return abortStackEndpointsUntil(s, 200*time.Millisecond)
}

func abortStackEndpointsUntil(s *stack.Stack, interval time.Duration) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			abortStackEndpoints(s)
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

func abortStackEndpoints(s *stack.Stack) {
	for _, endpoint := range s.RegisteredEndpoints() {
		if state, ok := endpoint.(interface{ State() uint32 }); ok {
			switch tcp.EndpointState(state.State()) {
			case tcp.StateClose, tcp.StateError:
				continue
			}
		}
		endpoint.Abort()
	}
}

// closeInstanceBounded closes a sing-box instance with a hard ceiling, returning
// once Close finishes or the ceiling elapses.
//
// cancel runs after Close returns or the ceiling passes, never before: an
// earlier cancel kills the WireGuard bind while the device is still up.
//
// Close runs in a goroutine. Synchronous Close (which we briefly used to avoid a
// goroutine leak under TUN/DNS handles) deadlocked the disconnect path for
// WireGuard / AmneziaWG sessions: the upstream wireguard endpoint's Close blocks
// on UDP socket teardown for many seconds, and while it ran the caller held e.mu
// — so the next manager.Disconnect() call (which also goes through engine.Stop →
// e.mu) never returned, freezing the UI until the process was killed. On timeout
// the goroutine is left running: a single stale sing-box instance is
// GC-collected eventually; a frozen disconnect button is not.
//
// log may be nil, and the ping probe engine passes nil on purpose: every line
// here describes the user's own session, and a probe sweep tearing down one
// throwaway engine per node would otherwise bury that session's log in its own
// bookkeeping.
// singBoxCloseCeiling caps how long Stop() waits for inst.Close() before
// returning control to Disconnect. Non-WireGuard instances now cancel boxCtx
// before Close so hung dials abort immediately; this ceiling mainly guards
// against a wedged Wintun Adapter.Close or WireGuard stack teardown. A var so
// tests can shorten it.
var singBoxCloseCeiling = 2500 * time.Millisecond

func closeInstanceBounded(inst *box.Box, boxCtx context.Context, cancel context.CancelFunc, ceiling time.Duration, log *logger.Logger) <-chan struct{} {
	if cancel == nil {
		cancel = func() {}
	}
	// Only WireGuard/AmneziaWG needs cancel() deferred until after Close
	// (an early cancel kills the WG bind while the device is still up). For
	// every other protocol (VLESS, Trojan, Hysteria2, XHTTP, gRPC, SS),
	// cancelling boxCtx up front immediately aborts in-flight dials and DoH
	// exchanges to a dead/unreachable server instead of stalling inst.Close()
	// for the full ceiling.
	hasWG := wgGVisorStack(boxCtx) != nil
	closeDone := make(chan struct{})
	started := time.Now()
	go func() {
		var stopAborting func()
		if hasWG {
			stopAborting = abortWGStackWhileClosing(boxCtx)
		} else {
			cancel()
			inst.CloseIdleConnections()
		}
		closeTrackedConnections(boxCtx, log)
		_ = inst.Close()
		if stopAborting != nil {
			stopAborting()
		}
		cancel()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		if elapsed := time.Since(started); elapsed > 1500*time.Millisecond && log != nil {
			log.Warning(fmt.Sprintf("[SING-BOX] Close занял %s", elapsed.Round(100*time.Millisecond)))
		}
	case <-time.After(ceiling):
		cancel()
		if log != nil {
			log.Warning("[SING-BOX] Close() timeout — продолжаем без ожидания (goroutine завершится позже)")
			dumpGoroutinesOnCloseHang(log)
		}
	}
	return closeDone
}

// closeCoreLogAfter closes the diagnostic sink once the instance's Close has
// actually finished — not when Stop returns.
//
// The difference matters precisely in the case the sink is usually opened for:
// closeInstanceBounded gives up on a hanging Close after its ceiling and leaves
// the goroutine running, and the core keeps logging from in there ("close
// endpoint/wireguard[proxy] take too much time to finish!"). Closing the file
// at Stop would cut the log off right before the part being investigated.
func closeCoreLogAfter(core *coreLogFile, done <-chan struct{}) {
	if core == nil {
		return
	}
	if done == nil {
		core.Close()
		return
	}
	go func() {
		<-done
		core.Close()
	}()
}

// dumpGoroutinesOnCloseHang writes every goroutine stack to a file the moment
// Close overruns its ceiling.
//
// Which service is blocking is knowable only from the inside: box.Close walks
// its services in a fixed order (endpoint before cache-file, among others) and
// a single slow one holds everything behind it. Without a stack dump the next
// investigation starts from the same log line this one did — "Close() timeout"
// and nothing else.
func dumpGoroutinesOnCloseHang(log *logger.Logger) {
	dir := filepath.Join(resultProxyDataDir(), "diag")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	path := filepath.Join(dir, fmt.Sprintf("close-hang-%s.txt", time.Now().Format("20060102-150405")))
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		return
	}
	log.Warning(fmt.Sprintf("[SING-BOX] Стеки горутин сохранены: %s", path))
}

// pendingCloseCeiling is how long a connect waits for the previous session to
// let go of the cache file. Two minutes was the longest hang measured; the
// wait is cancellable, so the cost of being generous here is only a spinner
// the user can stop, while being stingy puts back the failure this replaces.
const pendingCloseCeiling = 150 * time.Second

// errPreviousSessionClosing is returned when a new instance cannot start
// because the previous one has not finished closing.
var errPreviousSessionClosing = errors.New("предыдущая сессия ещё закрывается")

// awaitPendingClose blocks until the previous instance's Close() returns.
//
// It exists because of what that instance still owns while it hangs: box.Close
// shuts the cache file down LAST, after the endpoint it is stuck on, and the
// cache file is a bbolt database held under an exclusive file lock. Starting a
// new instance in that window does not degrade — it spends ten seconds inside
// bbolt.Open and dies with "initialize cache-file: timeout", a message that
// points at the new session instead of the old one. Measured on 14.09.2026
// with an AmneziaWG node whose Close took about two minutes: three connect
// attempts failed that way before the lock cleared by itself.
//
// Waiting is cancellable on purpose. Disconnect cancels the connect context
// before it touches the engine, so the button still works while this runs.
func awaitPendingClose(
	ctx context.Context,
	pending <-chan struct{},
	since time.Time,
	ceiling time.Duration,
	log *logger.Logger,
) error {
	if pending == nil {
		return nil
	}
	select {
	case <-pending:
		return nil
	default:
	}
	log.Warning("[SING-BOX] Предыдущая сессия ещё закрывается — ждём, иначе новая не получит файл кэша")
	select {
	case <-pending:
		log.Info(fmt.Sprintf("[SING-BOX] Предыдущая сессия закрылась за %s",
			time.Since(since).Round(100*time.Millisecond)))
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(ceiling):
		return fmt.Errorf("%w (%s)", errPreviousSessionClosing,
			time.Since(since).Round(time.Second))
	}
}

// shutdownInstanceLocked closes the running sing-box instance and removes the
// on-disk config. Caller must hold e.mu. Does not flip e.running — that is the
// caller's job, since Stop and reload have different semantics.
func (e *SingBoxEngine) shutdownInstanceLocked() {
	updateInboundPortValue.Store(0)
	cancel := e.cancel
	e.cancel = nil
	if e.instance != nil {
		inst := e.instance
		e.instance = nil
		e.pendingClose = closeInstanceBounded(inst, e.boxCtx, cancel, singBoxCloseCeiling, e.log)
		e.pendingSince = time.Now()
		e.boxCtx = nil
		closeCoreLogAfter(e.coreLog, e.pendingClose)
		e.coreLog = nil
	} else if cancel != nil {
		cancel()
	}
	if e.configPath != "" {
		os.Remove(e.configPath)
		e.configPath = ""
	}
}

// ApplyAppWhitelist replaces the active app whitelist by tearing down and
// rebuilding the sing-box instance with merged paths. The traffic counters
// and saved config are preserved across the reload. If the resulting whitelist
// is identical to the current one, this is a no-op. Returns nil if the engine
// is not running.
//
// There's a brief routing gap (~200-500ms) while the new instance starts —
// existing TCP/UDP flows survive at the OS level but new app-level
// connections during the gap may fail and retry. Acceptable trade-off
// versus leaving exclusion rules stale.
func (e *SingBoxEngine) ApplyAppWhitelist(paths []string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if !e.running.Load() {
		return nil
	}

	if appWhitelistEqual(e.savedCfg.AppWhitelist, paths) {
		return nil
	}

	newCfg := e.savedCfg
	newCfg.AppWhitelist = append([]string(nil), paths...)

	e.shutdownInstanceLocked()
	// Same hazard as a fresh connect: the instance just told to stop still owns
	// the cache file until its Close returns, and a reload that trips over that
	// leaves the user with no tunnel at all (running is flipped false below).
	if err := awaitPendingClose(e.savedCtx, e.pendingClose, e.pendingSince, pendingCloseCeiling, e.log); err != nil {
		e.running.Store(false)
		e.log.Error(fmt.Sprintf("[SING-BOX] Hot-reload не начат: %v", err))
		return err
	}
	e.pendingClose = nil
	if err := e.bootLocked(e.savedCtx, newCfg, false); err != nil {
		// Reload failed — engine is now stopped. Flip running so callers see
		// a consistent state and don't keep applying changes to a dead engine.
		e.running.Store(false)
		e.log.Error(fmt.Sprintf("[SING-BOX] Hot-reload failed: %v", err))
		return err
	}

	e.savedCfg = newCfg
	e.log.Info(fmt.Sprintf("[SING-BOX] App whitelist обновлён: %d записей", len(paths)))
	return nil
}

func appWhitelistEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]struct{}, len(a))
	for _, x := range a {
		seen[strings.ToLower(strings.TrimSpace(x))] = struct{}{}
	}
	for _, x := range b {
		if _, ok := seen[strings.ToLower(strings.TrimSpace(x))]; !ok {
			return false
		}
	}
	return true
}


func (e *SingBoxEngine) Stop() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if !e.running.Load() {
		return nil
	}

	e.shutdownInstanceLocked()
	e.savedCfg = EngineConfig{}
	e.savedCtx = nil
	e.verifiedTLSKey = nil
	e.running.Store(false)
	e.log.Info("[SING-BOX] Остановлен")

	return nil
}


func (e *SingBoxEngine) IsRunning() bool {
	return e.running.Load()
}


func (e *SingBoxEngine) GetTrafficStats() (up, down int64) {
	return e.uploadBytes.Load(), e.downloadBytes.Load()
}

func (e *SingBoxEngine) GetProxyTrafficStats() (up, down int64) {
	return e.proxyUploadBytes.Load(), e.proxyDownloadBytes.Load()
}

// vpnOutboundTag identifies the outbounds that carry traffic through the node.
// The adaptive outbound attributes its traffic once it picks the VPN path.
func vpnOutboundTag(outbound adapter.Outbound) string {
	if outbound == nil {
		return ""
	}
	switch tag := outbound.Tag(); tag {
	case "proxy", socks5ExitSelector, socks5ExitTag, socks5ExitNextTag:
		return tag
	}
	return ""
}

func (t *trafficTracker) downCounters(viaVPN bool) []*atomic.Int64 {
	if viaVPN {
		return []*atomic.Int64{t.download, t.proxyDownload}
	}
	return []*atomic.Int64{t.download}
}

func (t *trafficTracker) upCounters(viaVPN bool) []*atomic.Int64 {
	if viaVPN {
		return []*atomic.Int64{t.upload, t.proxyUpload}
	}
	return []*atomic.Int64{t.upload}
}

func (t *trafficTracker) RoutedConnection(
	_ context.Context,
	conn net.Conn,
	metadata adapter.InboundContext,
	_ adapter.Rule,
	matchOutbound adapter.Outbound,
) net.Conn {
	tag := vpnOutboundTag(matchOutbound)
	viaVPN := tag != ""
	if t.webAssets != nil && viaVPN && metadata.Inbound == "tun-in" && isWebTLS(metadata) {
		// Probe the routed address when known. A bare endpoint still uses
		// probe-in for its configured tunnel DNS when the name is unresolved.
		var dial probeDialContext
		if tag != "proxy" || probeTargetKey(metadata) != "" {
			dial = routedProbeDialer(metadata, matchOutbound, func(ctx context.Context, network, address string) (net.Conn, error) {
				return matchOutbound.DialContext(ctx, network, M.ParseSocksaddr(address))
			})
		}
		t.webAssets.discover(smartHost(&metadata), true, dial, probePageDiscovery)
	}
	// Read gets data from the client. Write returns data to the client.
	wrapped := bufio.NewInt64CounterConn(conn, t.upCounters(viaVPN), t.downCounters(viaVPN))
	if !viaVPN {
		return wrapped
	}
	host, dest, logged := t.logConnection(metadata, tag)
	if !logged {
		return wrapped
	}
	return &trackedConn{
		Conn:     wrapped,
		host:     host,
		dest:     dest,
		server:   t.server,
		protocol: t.protocol,
		mode:     t.mode,
		log:      t.log,
		start:    time.Now(),
		isSub:    t.isSub,
	}
}

func (t *trafficTracker) RoutedPacketConnection(
	_ context.Context,
	conn N.PacketConn,
	metadata adapter.InboundContext,
	_ adapter.Rule,
	matchOutbound adapter.Outbound,
) N.PacketConn {
	tag := vpnOutboundTag(matchOutbound)
	viaVPN := tag != ""
	if viaVPN {
		t.logConnection(metadata, tag)
	}
	return bufio.NewInt64CounterPacketConn(conn, t.upCounters(viaVPN), nil, t.downCounters(viaVPN), nil)
}

// RoutedFlow is the third method sing-box 1.14 added to adapter.ConnectionTracker.
// It covers traffic the router hands to an outbound as a raw L3 flow instead of
// a connection, and for this client that is not a corner case: the TUN asks the
// router about every new flow (Router.PreMatch), and a WireGuard endpoint —
// which is what a WG or AmneziaWG node is here, under the "proxy" tag — answers
// PreMatchFlow for every network and implements tun.Port. So on those nodes the
// packets are forwarded at L3 and never become a net.Conn: RoutedConnection and
// RoutedPacketConnection are simply never called, and returning nil here would
// leave the speed indicator and the watchdog's traffic veto reading zero for the
// whole session. Plain proxy outbounds (VLESS, Trojan, hysteria2, …) are not
// FlowOutbound at all and keep taking the connection path.
//
// ICMP is deliberately excluded. `direct` is a FlowOutbound solely for ICMP
// (PreMatchFlow in protocol/direct/outbound.go), so every ping would arrive
// here; ping bytes never fed these counters before 1.14 and must not start.
func (t *trafficTracker) RoutedFlow(
	_ context.Context,
	metadata adapter.InboundContext,
	_ adapter.Rule,
	matchOutbound adapter.Outbound,
) tun.FlowTracker {
	if metadata.Network == N.NetworkICMP {
		return nil
	}
	tag := vpnOutboundTag(matchOutbound)
	viaVPN := tag != ""
	if viaVPN {
		t.logConnection(metadata, tag)
	}
	return &flowCounter{
		down: t.downCounters(viaVPN),
		up:   t.upCounters(viaVPN),
	}
}

// flowCounter books a forwarded flow into the same counters a wrapped
// connection feeds. Forward is client→server (upload), reverse is the way back,
// matching the core's own flowLogger (route/flow_tracker.go).
type flowCounter struct {
	down []*atomic.Int64
	up   []*atomic.Int64
}

func (f *flowCounter) AttachFlow(tun.FlowHandle) {}

func (f *flowCounter) CountForward(n int) {
	for _, c := range f.up {
		c.Add(int64(n))
	}
}

func (f *flowCounter) CountReverse(n int) {
	for _, c := range f.down {
		c.Add(int64(n))
	}
}

func (f *flowCounter) FlowEstablished() {}

func (f *flowCounter) CloseFlow(tun.FlowCloseReason) {}

// rotateLogged drops every entry in the dedup map and resets the counter.
// Called from the hot path once the unique-host count crosses the threshold.
// Safe under concurrent callers: the mutex serializes rotations and the
// re-check inside prevents a stampede where many goroutines simultaneously
// observe count > threshold.
func (t *trafficTracker) rotateLogged() {
	t.rotateMu.Lock()
	defer t.rotateMu.Unlock()
	if t.count.Load() <= loggedRotateThreshold {
		return
	}
	t.logged.Range(func(k, _ any) bool {
		t.logged.Delete(k)
		return true
	})
	t.count.Store(0)
	t.log.Info(fmt.Sprintf("[CONN] Буфер детализации очищен (превышен порог %d уникальных хостов)", loggedRotateThreshold))
}

// attributeProxyConn books everything that flows through conn to the node
// counters, on top of whatever totals it is already feeding.
//
// Like RoutedConnection, this wraps the inbound connection. Reads count as
// upload and writes count as download.
func (t *trafficTracker) attributeProxyConn(conn net.Conn) net.Conn {
	return bufio.NewInt64CounterConn(conn,
		[]*atomic.Int64{t.proxyUpload},
		[]*atomic.Int64{t.proxyDownload})
}

// attributeProxyPacketConn is attributeProxyConn for a UDP flow. Same job,
// same reason it exists separately from RoutedPacketConnection: the tracker
// runs before the smart outbound has chosen, so the node's share of a flow it
// decides to tunnel has to be booked here instead.
func (t *trafficTracker) attributeProxyPacketConn(conn N.PacketConn) N.PacketConn {
	return bufio.NewInt64CounterPacketConn(conn,
		[]*atomic.Int64{t.proxyUpload}, nil,
		[]*atomic.Int64{t.proxyDownload}, nil)
}

// logConnection reports the first connection for a host and outbound tag.
func (t *trafficTracker) logConnection(metadata adapter.InboundContext, tag string) (string, string, bool) {
	dest := metadata.Destination.String()
	host := metadata.Domain
	if tag == smartOutboundTag && host == "" {
		host = metadata.Destination.Fqdn
	}
	if dest == "" || host == "" {
		return "", "", false
	}

	key := host + "→" + tag
	if _, loaded := t.logged.LoadOrStore(key, struct{}{}); loaded {
		return host, dest, false
	}
	if t.count.Add(1) > loggedRotateThreshold {
		t.rotateLogged()
	}

	viaStr := fmt.Sprintf(" | via %s", t.server)
	if t.isSub {
		viaStr = ""
	}
	msg := fmt.Sprintf("[CONN] %s -> %s%s | status: connected", host, dest, viaStr)
	t.log.LogWithSource(msg, logger.TypeInfo, host, "", host)
	return host, dest, true
}


func marshalDiagnosticConfig(cfg SingBoxConfig) ([]byte, error) {
	for i, out := range cfg.Outbounds {
		if out.Tag == socks5ExitTag {
			cfg.Outbounds = slices.Clone(cfg.Outbounds)
			cfg.Outbounds[i].Username = ""
			cfg.Outbounds[i].Password = ""
			break
		}
	}
	return json.MarshalIndent(cfg, "", "  ")
}

func (e *SingBoxEngine) GetConfigJSON() (string, error) {
	e.mu.Lock()
	cached := e.lastConfigJSON
	path := e.configPath
	e.mu.Unlock()
	if cached != "" {
		return cached, nil
	}
	if path == "" {
		return "", fmt.Errorf("no config available")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading config: %w", err)
	}
	return string(data), nil
}
