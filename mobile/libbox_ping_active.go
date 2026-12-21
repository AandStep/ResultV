package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/experimental/libbox"
	M "github.com/sagernet/sing/common/metadata"
	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
)

// PingActiveWireGuard uses the existing peer. A second session with the same
// key would move the server's reply address away from the running tunnel.
func PingActiveWireGuard(server *libbox.CommandServer, host, optionsJSON string) (string, error) {
	if server == nil || server.StartedService == nil {
		return "", errors.New("VPN is not running")
	}
	instance := server.Instance()
	if instance == nil || instance.Box() == nil {
		return "", errors.New("VPN is not running")
	}
	endpoint, ok := instance.Box().Outbound().Outbound("proxy")
	if !ok || endpoint.Type() != C.TypeWireGuard {
		return "", errors.New("WireGuard is not active")
	}
	result := pingActiveWireGuard(host, endpoint.DialContext, decodePingOptions(optionsJSON))
	if instance != server.Instance() {
		return "", errors.New("VPN changed during ping")
	}
	b, err := json.Marshal(result)
	return string(b), err
}

func pingActiveWireGuard(host string, dial func(context.Context, string, M.Socksaddr) (net.Conn, error), opts proxy.PingOptions) PingResult {
	ctx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
	defer cancel()
	if opts.Type == config.PingTypeAuto {
		if ms, ok := proxy.WireGuardEcho(host, opts.Timeout); ok {
			return PingResult{LatencyMs: ms, Reachable: true, CheckType: "icmp"}
		}
	}
	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			dst := M.ParseSocksaddr(address)
			// Resolve outside the VPN as on desktop. A FakeIP from the
			// session's DNS router isn't routable by a WireGuard peer.
			if dst.IsDomain() {
				resolveCtx, stop := context.WithTimeout(ctx, min(opts.Timeout/3, time.Second))
				defer stop()
				addrs, err := net.DefaultResolver.LookupNetIP(resolveCtx, "ip4", dst.Fqdn)
				if err != nil {
					return nil, err
				}
				if len(addrs) == 0 {
					return nil, errors.New("no IPv4 address")
				}
				dst = M.Socksaddr{Addr: addrs[0].Unmap(), Port: dst.Port}
			}
			return dial(ctx, "tcp", dst)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	method := http.MethodHead
	if opts.Type == config.PingTypeHTTPGet {
		method = http.MethodGet
	}
	ms, ok, reason := proxy.PingHTTPClient(ctx, client, method, opts.TestURL)
	return PingResult{LatencyMs: ms, Reachable: ok, Reason: reason, CheckType: "tunnel_http"}
}
