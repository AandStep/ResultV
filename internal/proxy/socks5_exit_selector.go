package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/group"
	"github.com/sagernet/sing-box/route/rule"
	"github.com/sagernet/sing-tun"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"

	"resultproxy-wails/internal/config"
)

const (
	socks5ExitOutboundType = "resultv-socks5-exit"
	socks5ExitSelectorType = "resultv-socks5-exit-selector"
	socks5ExitTag          = "socks5-exit"
	socks5ExitNextTag      = "socks5-exit-next"
	socks5ExitSelector     = "socks5-exit-switch"
)

var errSocks5ExitUnavailable = errors.New("SOCKS5 exit is unavailable on this connection")

// A session without an active exit is built exactly as it was before the SOCKS5
// exit existed.
func socks5ExitWired(profile *config.Socks5ExitConfig) bool {
	return profile.IsActive()
}

func addSocks5Exit(sb *SingBoxConfig, cfg EngineConfig) {
	if !socks5ExitWired(cfg.Socks5Exit) {
		return
	}
	p := cfg.Socks5Exit
	exit := SBOutbound{
		Type: socks5ExitOutboundType, Tag: socks5ExitTag, Version: "5", Network: "tcp", Detour: "proxy",
		Server: p.Host, ServerPort: p.Port, Username: p.Username, Password: p.Password,
	}
	exit.DomainResolver = firstDetourServerTag(sb.DNS.Servers, "proxy")
	next := exit
	next.Tag, next.Server, next.ServerPort, next.Username, next.Password = socks5ExitNextTag, "", 0, "", ""
	sb.Outbounds = append(sb.Outbounds, exit, next, SBOutbound{
		Type: socks5ExitSelectorType, Tag: socks5ExitSelector, Outbounds: []string{"proxy", socks5ExitTag, socks5ExitNextTag},
		Default: socks5ExitTag, InterruptExistConnections: true,
	})
	if !socks5ExitListActive(cfg) {
		routeVPNThroughSocks5Exit(sb)
	}
	if cfg.Mode == ProxyModeTunnel || cfg.FirstHopProbePort != 0 {
		probe := []SBRouteRule{{Inbound: []string{probeInboundTag}, Action: "route", Outbound: "proxy"}}
		if proxyIsEndpoint(cfg.Proxy) {
			probe = resolveBeforeEndpoint(probe, firstDetourServerTag(sb.DNS.Servers, "proxy"))
		}
		sb.Route.Rules = append(probe, sb.Route.Rules...)
	}
}

func routeVPNThroughSocks5Exit(sb *SingBoxConfig) {
	for i := range sb.Route.Rules {
		rule := &sb.Route.Rules[i]
		if rule.Outbound != "proxy" || slices.Contains(rule.Inbound, updateInboundTag) || slices.Contains(rule.Inbound, probeInboundTag) {
			continue
		}
		rule.Outbound = socks5ExitSelector
	}
	if sb.Route.Final == "proxy" {
		sb.Route.Final = socks5ExitSelector
	}
	for i := range sb.Outbounds {
		if sb.Outbounds[i].Tag == smartOutboundTag || sb.Outbounds[i].Tag == webAssetsOutboundTag {
			sb.Outbounds[i].Outbounds = []string{"direct", socks5ExitSelector}
		}
	}
}

func registerSocks5ExitOutbounds(registry *outbound.Registry) {
	outbound.Register[option.SelectorOutboundOptions](registry, socks5ExitSelectorType, newSocks5ExitSelector)
	outbound.Register[option.SOCKSOutboundOptions](registry, socks5ExitOutboundType, newSocks5ExitOutbound)
}

func newSocks5ExitSelector(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.SelectorOutboundOptions) (adapter.Outbound, error) {
	// The manager chooses the initial exit for each session. The stock selector
	// gives cached choices priority over Default, even before the TUN can start.
	// Keep the shared cache available to DNS and other outbounds.
	ctx = service.ContextWith[adapter.CacheFile](service.ExtendContext(ctx), nil)
	inner, err := group.NewSelector(ctx, router, logger, tag, options)
	if err != nil {
		return nil, err
	}
	return &socks5ExitSwitch{
		Outbound: inner, selector: inner.(*group.Selector),
		outbounds:  service.FromContext[adapter.OutboundManager](ctx),
		connection: service.FromContext[adapter.ConnectionManager](ctx),
	}, nil
}

var _ adapter.Lifecycle = (*socks5ExitSwitch)(nil)

// Do not expose OutboundGroup here. TUN pre-match unwraps groups and would
// cache a WireGuard raw flow that the selector cannot interrupt on a switch.
type socks5ExitSwitch struct {
	adapter.Outbound
	selector   *group.Selector
	outbounds  adapter.OutboundManager
	connection adapter.ConnectionManager
	raw        adapter.FlowOutbound
	mu         sync.RWMutex
	revision   uint64
}

func (s *socks5ExitSwitch) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	if stage == adapter.StartStateStart {
		firstHop, _ := s.outbounds.Outbound("proxy")
		s.raw, _ = firstHop.(adapter.FlowOutbound)
	}
	return s.selector.Start(stage, scope)
}

func (s *socks5ExitSwitch) Now() string {
	if selected := s.selector.Selected(""); selected != nil {
		return selected.Tag()
	}
	return ""
}

func (s *socks5ExitSwitch) Network() []string {
	networks := s.selector.Network()
	// Accept UDP into the switch so the router can hand it to our rejection
	// path instead of logging an unsupported outbound for every QUIC retry.
	if !slices.Contains(networks, N.NetworkUDP) {
		networks = append(slices.Clone(networks), N.NetworkUDP)
	}
	if s.raw != nil && !slices.Contains(networks, N.NetworkICMP) {
		return append(slices.Clone(networks), N.NetworkICMP)
	}
	return networks
}

// Preserve real echo requests for WireGuard when SOCKS5 is off. TCP and UDP
// use connection forwarding so switching can interrupt their old route.
func (s *socks5ExitSwitch) PreMatchFlow(network string, dest netip.Addr) adapter.PreMatchAction {
	if network == N.NetworkUDP && !s.canForwardUDP() {
		return adapter.PreMatchReject
	}
	if s.raw == nil || network != N.NetworkICMP {
		return adapter.PreMatchContinue
	}
	if s.Now() != "proxy" {
		return adapter.PreMatchDrop
	}
	return s.raw.PreMatchFlow(network, dest)
}

func (s *socks5ExitSwitch) canForwardUDP() bool {
	return slices.Contains(s.selector.Network(), N.NetworkUDP)
}

func (s *socks5ExitSwitch) NewPacketConnection(ctx context.Context, conn N.PacketConn, metadata adapter.InboundContext, onClose N.CloseHandlerFunc) {
	if !s.canForwardUDP() {
		N.CloseOnHandshakeFailure(conn, onClose, &rule.RejectedError{Cause: rule.ErrReset})
		return
	}
	s.connection.NewPacketConnection(ctx, s, conn, metadata, onClose)
}

func (s *socks5ExitSwitch) PortAddresses() (netip.Addr, netip.Addr) {
	return s.raw.PortAddresses()
}

func (s *socks5ExitSwitch) PortMTU() uint32 {
	return s.raw.PortMTU()
}

func (s *socks5ExitSwitch) AttachReturn(path tun.Return) error {
	return s.raw.AttachReturn(path)
}

func (s *socks5ExitSwitch) DetachReturn(path tun.Return) error {
	return s.raw.DetachReturn(path)
}

func (s *socks5ExitSwitch) WritePackets(packets [][]byte) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.Now() != "proxy" {
		return nil
	}
	return s.raw.WritePackets(packets)
}

func (s *socks5ExitSwitch) SelectOutbound(tag string) bool {
	return s.selectOutbound(tag, nil)
}

func (s *socks5ExitSwitch) selectOutbound(tag string, updateEgress func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.Now()
	if !s.selector.SelectOutbound(tag) {
		return false
	}
	if old != tag {
		s.revision++
	}
	if updateEgress != nil {
		updateEgress()
	}
	return true
}

func smartEgressKey(cfg EngineConfig) string {
	node := AutoNodeKeyOf(cfg.Proxy)
	p := cfg.Socks5Exit
	if !p.IsActive() {
		return node
	}
	exit, _ := config.NormalizeSocks5ExitConfig(*p)
	return fmt.Sprintf("%s/%q/%d/%q/%q/%t", node, exit.Host, exit.Port, exit.Username, exit.Password, exit.HasLists())
}

func (s *socks5ExitSwitch) currentRevision() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.revision
}

func (s *socks5ExitSwitch) DialContext(ctx context.Context, network string, target M.Socksaddr) (net.Conn, error) {
	rev := s.currentRevision()
	conn, err := s.selector.DialContext(ctx, network, target)
	if err == nil && s.currentRevision() != rev {
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	return conn, err
}

func (s *socks5ExitSwitch) ListenPacket(ctx context.Context, target M.Socksaddr) (net.PacketConn, error) {
	rev := s.currentRevision()
	conn, err := s.selector.ListenPacket(ctx, target)
	if err == nil && s.currentRevision() != rev {
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	return conn, err
}

func (e *SingBoxEngine) SetSocks5Exit(profile *config.Socks5ExitConfig) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.instance == nil || !e.running.Load() {
		return errSocks5ExitUnavailable
	}
	out, _ := e.instance.Outbound().Outbound(socks5ExitSelector)
	selector, ok := out.(*socks5ExitSwitch)
	if !ok {
		return errSocks5ExitUnavailable
	}
	tag := "proxy"
	if profile.IsActive() {
		tag = socks5ExitTag
		if selector.Now() == tag {
			tag = socks5ExitNextTag
		}
		out, _ := e.instance.Outbound().Outbound(tag)
		slot, ok := out.(*socks5ExitSlot)
		if !ok {
			return errSocks5ExitUnavailable
		}
		if err := slot.setProfile(profile); err != nil {
			return err
		}
	}
	cfg := e.savedCfg
	cfg.Socks5Exit = profile
	if !selector.selectOutbound(tag, func() {
		if cfg.Verdicts != nil {
			cfg.Verdicts.SetEgress(smartEgressKey(cfg))
		}
	}) {
		return errors.New("SOCKS5 selector could not apply the requested exit")
	}
	e.savedCfg.Socks5Exit = profile
	return nil
}
