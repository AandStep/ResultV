package mobile

import (
	"context"
	"errors"
	M "github.com/sagernet/sing/common/metadata"
	"net"
	"testing"
)

func TestPingActiveUsesOnlyExistingEndpoint(t *testing.T) {
	calls := 0
	res := pingActiveWireGuard("192.0.2.1", func(ctx context.Context, network string, dst M.Socksaddr) (net.Conn, error) {
		calls++
		if dst.String() != "192.0.2.9:443" || network != "tcp" {
			t.Fatalf("unexpected dial %s %s", network, dst)
		}
		return nil, errors.New("unavailable")
	}, decodePingOptions(`{"pingType":"http_head","pingTestUrl":"https://192.0.2.9/"}`))
	if calls == 0 || res.Reachable || res.Reason == "" {
		t.Fatalf("calls=%d result=%+v", calls, res)
	}
}
func TestPingActiveNoSession(t *testing.T) {
	if _, err := PingActiveWireGuard(nil, "", ""); err == nil {
		t.Fatal("no active session")
	}
}
