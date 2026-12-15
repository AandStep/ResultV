package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/route"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"resultproxy-wails/internal/verdict"
)

type learnRig struct {
	s      *smartOutbound
	clock  time.Time
	probes atomic.Int32
}

func newLearnRig(t *testing.T, answer verdict.Decision) *learnRig {
	t.Helper()
	r := &learnRig{clock: time.Now()}
	r.s = &smartOutbound{
		store:  choiceStore(t),
		health: newDirectHealth(nil),
		probes: newProbeGate(nil),
		now:    func() time.Time { return r.clock },
		probe: func(ctx context.Context, host string, gate *probeGate, _ func(verdict.Decision)) verdict.Decision {
			r.probes.Add(1)
			return answer
		},
	}
	return r
}

func (r *learnRig) settle(t *testing.T, host string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for r.probes.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the probe never ran")
		}
		time.Sleep(2 * time.Millisecond)
	}
	waitNotInflight(t, r.s, host)
}

var nodeWon = raceResult{ViaProxy: true}
var directWon = raceResult{}

func (s *smartOutbound) noteRace(metadata adapter.InboundContext, res raceResult) {
	s.noteRaceInScope(metadata, res, s.store.ProbeScope())
}

func TestFirstHTTPSConnectionUsesVPNBeforeAConfirmedVerdict(t *testing.T) {
	r := newLearnRig(t, verdict.Unknown)
	s := r.s
	proxy := &recordingMember{tag: "proxy"}
	s.proxy = proxy
	s.direct = &recordingMember{tag: "direct"}
	release := make(chan struct{})
	s.probe = func(_ context.Context, _ string, _ *probeGate, publish func(verdict.Decision)) verdict.Decision {
		publish(verdict.Proxy)
		<-release
		return verdict.Direct
	}
	t.Cleanup(func() {
		close(release)
		waitNotInflight(t, s, "slow.example")
	})

	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	errs := make(chan error, 1)
	go s.NewConnection(ctx, server, udpMetadata("slow.example", 443), func(err error) { errs <- err })
	if _, err := client.Write([]byte{22, 3, 1, 0, 4, 1, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errs:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("the first HTTPS connection waited for a confirmed verdict")
	}
	if len(proxy.handed) != 1 {
		t.Fatal("the VPN did not serve the first HTTPS connection")
	}
	if rec, ok := s.store.Lookup("slow.example"); ok {
		t.Fatalf("a provisional VPN route was persisted: %+v", rec)
	}
}

type testTCPMember struct {
	adapter.Outbound
	dial raceDialer
}

func (m *testTCPMember) DialContext(ctx context.Context, _ string, _ M.Socksaddr) (net.Conn, error) {
	return m.dial(ctx)
}

func TestFirstHTTPSRequestRetriesWhenDirectClosesAfterClientHello(t *testing.T) {
	const host = "first.example.com"
	const body = "the first request completed through the VPN"
	for _, path := range []struct {
		name    string
		learned bool
		healthy bool
		alert   []byte
	}{
		{name: "cold probe chose Direct"},
		{name: "learned Direct", learned: true},
		{name: "learned Direct receives close_notify", learned: true, alert: []byte{21, 3, 3, 0, 2, 1, 0}},
		{name: "working Direct keeps its connection", learned: true, healthy: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer site.Close()
			r := newLearnRig(t, verdict.Proxy)
			s := r.s
			s.logger = log.NewNOPFactory().NewLogger("smart-test")
			s.connection = route.NewConnectionManager(t.Context(), s.logger)
			s.now = testGate().now
			if path.learned {
				s.store.Learn(host, verdict.Direct)
			} else {
				s.probe = func(_ context.Context, _ string, _ *probeGate, publish func(verdict.Decision)) verdict.Decision {
					publish(verdict.Direct)
					return verdict.Unknown
				}
			}
			var directAttempts, vpnAttempts atomic.Int32
			directListener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer directListener.Close()
			directClosed := make(chan error, 1)
			if !path.healthy {
				go func() {
					conn, err := directListener.Accept()
					if err != nil {
						directClosed <- err
						return
					}
					defer conn.Close()
					_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
					var header [5]byte
					if _, err = io.ReadFull(conn, header[:]); err == nil {
						_, err = io.CopyN(io.Discard, conn, int64(header[3])<<8|int64(header[4]))
					}
					if err == nil && len(path.alert) > 0 {
						_, err = conn.Write(path.alert)
					}
					directClosed <- err
				}()
			}
			s.direct = &testTCPMember{dial: func(ctx context.Context) (net.Conn, error) {
				directAttempts.Add(1)
				addr := directListener.Addr()
				if path.healthy {
					addr = site.Listener.Addr()
				}
				return (&net.Dialer{}).DialContext(ctx, "tcp", addr.String())
			}}
			s.proxy = &testTCPMember{dial: func(ctx context.Context) (net.Conn, error) {
				vpnAttempts.Add(1)
				return (&net.Dialer{}).DialContext(ctx, "tcp", site.Listener.Addr().String())
			}}

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			meta := udpMetadata(host, 443)
			meta.Protocol = C.ProtocolTLS
			transport := site.Client().Transport.(*http.Transport).Clone()
			transport.TLSClientConfig = &tls.Config{RootCAs: transport.TLSClientConfig.RootCAs, ServerName: "example.com"}
			transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
				client, conn := net.Pipe()
				go s.NewConnection(ctx, conn, meta, nil)
				return client, nil
			}
			defer transport.CloseIdleConnections()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := (&http.Client{Transport: transport}).Do(req)
			if err != nil {
				t.Fatalf("first request failed after %d Direct and %d VPN attempts: %v", directAttempts.Load(), vpnAttempts.Load(), err)
			}
			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || string(got) != body {
				t.Fatalf("first response: status=%d body=%q err=%v", resp.StatusCode, got, err)
			}
			var wantVPN int32 = 1
			if path.healthy {
				wantVPN = 0
			}
			if directAttempts.Load() != 1 || vpnAttempts.Load() != wantVPN {
				t.Fatalf("attempts: got %d Direct, %d VPN; want 1 Direct, %d VPN", directAttempts.Load(), vpnAttempts.Load(), wantVPN)
			}
			if path.healthy {
				time.Sleep(30 * time.Millisecond)
				if got := r.probes.Load(); got != 0 {
					t.Fatalf("healthy learned Direct triggered %d background probes", got)
				}
				if rec, ok := s.store.Lookup(host); !ok || rec.Decision != verdict.Direct {
					t.Fatalf("healthy learned Direct verdict changed: %+v (found=%v)", rec, ok)
				}
			} else {
				if err := <-directClosed; err != nil {
					t.Fatalf("Direct did not receive a full TLS record: %v", err)
				}
				if path.learned {
					r.settle(t, host)
					if rec, ok := s.store.Lookup(host); !ok || rec.Decision != verdict.Proxy {
						t.Fatalf("the comparison did not replace the failed Direct verdict: %+v", rec)
					}
				}
			}
		})
	}
}

func TestNonReplayableUnknownTLSStillFallsBackToVPN(t *testing.T) {
	const host = "split-hello.example.com"
	r := newLearnRig(t, verdict.Unknown)
	s := r.s
	s.logger = log.NewNOPFactory().NewLogger("smart-test")
	s.connection = route.NewConnectionManager(t.Context(), s.logger)
	s.now = testGate().now
	s.direct = &failedDirectMember{}

	vpnListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vpnListener.Close()
	go func() {
		conn, err := vpnListener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 64)
		if _, err := conn.Read(buf); err != nil {
			return
		}
		_, _ = conn.Write([]byte("vpn-ok"))
	}()
	var vpnAttempts atomic.Int32
	s.proxy = &testTCPMember{dial: func(ctx context.Context) (net.Conn, error) {
		vpnAttempts.Add(1)
		return (&net.Dialer{}).DialContext(ctx, "tcp", vpnListener.Addr().String())
	}}

	client, conn := net.Pipe()
	defer client.Close()
	defer conn.Close()
	meta := udpMetadata(host, 443)
	meta.Protocol = C.ProtocolTLS
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go s.NewConnection(ctx, conn, meta, nil)

	// Fragmented ClientHello: recordSize=5, but handshake helloSize=20 (> 5-4),
	// so readSmartClientHello marks it non-replayable.
	fragment := []byte{22, 3, 1, 0, 5, 1, 0, 0, 20, 0}
	if _, err := client.Write(fragment); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	reply := make([]byte, 6)
	if _, err := io.ReadFull(client, reply); err != nil || string(reply) != "vpn-ok" {
		t.Fatalf("reply = %q, err = %v (vpnAttempts=%d)", reply, err, vpnAttempts.Load())
	}
	if vpnAttempts.Load() != 1 {
		t.Fatalf("vpnAttempts = %d, want 1", vpnAttempts.Load())
	}
}

type failedDirectMember struct {
	recordingMember
	attempts int
}

func (d *failedDirectMember) DialContext(context.Context, string, M.Socksaddr) (net.Conn, error) {
	d.attempts++
	return nil, errors.New("test direct connection refused")
}

func TestLearnedDirectDialFailureRetriesTheFirstConnection(t *testing.T) {
	const host = "learned.example.com"
	r := newLearnRig(t, verdict.Unknown)
	s := r.s
	direct := &failedDirectMember{}
	vpn := &recordingMember{tag: "proxy"}
	s.direct, s.proxy = direct, vpn
	s.connection = &fakeConnectionManager{}
	s.now = testGate().now
	s.store.Learn(host, verdict.Direct)
	meta := udpMetadata(host, 443)
	meta.Protocol = C.ProtocolTLS
	client, conn := net.Pipe()
	defer client.Close()
	defer conn.Close()
	s.NewConnection(context.Background(), conn, meta, func(err error) {
		if err != nil {
			t.Errorf("the first connection failed: %v", err)
		}
	})
	if direct.attempts != 1 || len(vpn.handed) != 1 {
		t.Fatalf("attempts: %d direct, %d VPN", direct.attempts, len(vpn.handed))
	}
	r.settle(t, host)
	if _, ok := s.store.Lookup(host); ok {
		t.Fatal("an unconfirmed retry left a learned route")
	}
}

type scriptedReadConn struct {
	net.Conn
	reads []func([]byte) (int, error)
}

func (c *scriptedReadConn) Read(p []byte) (int, error) {
	if len(c.reads) == 0 {
		return 0, net.ErrClosed
	}
	fn := c.reads[0]
	c.reads = c.reads[1:]
	return fn(p)
}

type hookedDialMember struct {
	recordingMember
	conn net.Conn
}

func (m *hookedDialMember) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	_, _ = m.recordingMember.DialContext(ctx, network, destination)
	return m.conn, nil
}

type scriptedConnectionManager struct {
	fakeConnectionManager
	handle func(remote net.Conn, onClose N.CloseHandlerFunc)
}

func (m *scriptedConnectionManager) NewConnection(_ context.Context, dialer N.Dialer, _ net.Conn, metadata adapter.InboundContext, onClose N.CloseHandlerFunc) {
	remote, err := dialer.DialContext(context.Background(), N.NetworkTCP, metadata.Destination)
	if err != nil {
		if onClose != nil {
			onClose(err)
		}
		return
	}
	m.handle(remote, onClose)
}

func TestLearnedDirectEarlyResetInvalidatesAndRechecks(t *testing.T) {
	const host = "reset-early.example.com"
	r := newLearnRig(t, verdict.Proxy)
	s := r.s
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	resetErr := &net.OpError{Op: "read", Net: "tcp", Addr: c2.RemoteAddr(), Err: testResetErrno()}
	s.direct = &hookedDialMember{
		conn: &scriptedReadConn{
			Conn: c2,
			reads: []func([]byte) (int, error){
				func([]byte) (int, error) { return 0, resetErr },
			},
		},
	}
	s.proxy = &recordingMember{tag: "proxy"}
	s.connection = &scriptedConnectionManager{
		handle: func(remote net.Conn, onClose N.CloseHandlerFunc) {
			buf := make([]byte, 16)
			_, _ = remote.Read(buf)
			// Even if the upload half exits last with net.ErrClosed, the early
			// reset on remote must still invalidate the Direct verdict.
			onClose(net.ErrClosed)
		},
	}
	s.now = testGate().now
	s.store.Learn(host, verdict.Direct)
	meta := udpMetadata(host, 443)
	meta.Protocol = C.ProtocolTLS
	client, conn := net.Pipe()
	defer client.Close()
	defer conn.Close()
	s.NewConnection(context.Background(), conn, meta, func(error) {})
	r.settle(t, host)
	if rec, ok := s.store.Lookup(host); !ok || rec.Decision != verdict.Proxy {
		t.Fatalf("early reset did not trigger recheck to Proxy: %+v (found=%v)", rec, ok)
	}
}

func TestLearnedDirectIdleResetAfterServerBytesKeepsVerdict(t *testing.T) {
	const host = "reset-idle.example.com"
	r := newLearnRig(t, verdict.Proxy)
	s := r.s
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	resetErr := &net.OpError{Op: "read", Net: "tcp", Addr: c2.RemoteAddr(), Err: testResetErrno()}
	s.direct = &hookedDialMember{
		conn: &scriptedReadConn{
			Conn: c2,
			reads: []func([]byte) (int, error){
				func(p []byte) (int, error) { return copy(p, "TLS"), nil },
				func([]byte) (int, error) { return 0, resetErr },
			},
		},
	}
	s.proxy = &recordingMember{tag: "proxy"}
	s.connection = &scriptedConnectionManager{
		handle: func(remote net.Conn, onClose N.CloseHandlerFunc) {
			buf := make([]byte, 16)
			_, _ = remote.Read(buf)
			_, err := remote.Read(buf)
			onClose(err)
		},
	}
	s.now = testGate().now
	s.store.Learn(host, verdict.Direct)
	meta := udpMetadata(host, 443)
	meta.Protocol = C.ProtocolTLS
	client, conn := net.Pipe()
	defer client.Close()
	defer conn.Close()
	s.NewConnection(context.Background(), conn, meta, func(error) {})
	time.Sleep(30 * time.Millisecond)
	if r.probes.Load() != 0 {
		t.Fatalf("idle reset after server data triggered %d rechecks", r.probes.Load())
	}
	if rec, ok := s.store.Lookup(host); !ok || rec.Decision != verdict.Direct {
		t.Fatalf("idle reset invalidated healthy Direct: %+v (found=%v)", rec, ok)
	}
}

func TestHTTPSDirectFirstBytesDoNotBecomeAVerdict(t *testing.T) {
	r := newLearnRig(t, verdict.Unknown)
	meta := udpMetadata("partial.example", 443)
	r.s.noteRace(meta, directWon)
	r.settle(t, "partial.example")
	if rec, ok := r.s.store.Lookup("partial.example"); ok {
		t.Fatalf("the direct path taught a verdict without a usable HTTPS response: %+v", rec)
	}
}

func TestSmartProbeResultIsDiscardedAfterContextChange(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*verdict.Store)
	}{
		{"network", func(s *verdict.Store) { s.SetNamespace("new-link") }},
		{"clear", func(s *verdict.Store) { s.ClearLearned() }},
		{"exit", func(s *verdict.Store) { s.SetEgress("new-exit") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const host = "context.example"
			r := newLearnRig(t, verdict.Proxy)
			s := r.s
			started, release := make(chan struct{}), make(chan struct{})
			s.probe = func(_ context.Context, _ string, _ *probeGate, _ func(verdict.Decision)) verdict.Decision {
				close(started)
				<-release
				return verdict.Proxy
			}
			s.store.SetNamespace("old-link")
			attempt := s.recheckAsync(host, adapter.InboundContext{})
			<-started
			tt.change(s.store)
			close(release)
			<-attempt.ready
			if _, found := s.store.Lookup(host); found {
				t.Fatal("an old HTTPS probe populated the active cache")
			}
		})
	}
}

func TestNodeWinningOneRaceWritesNoVerdict(t *testing.T) {
	r := newLearnRig(t, verdict.Unknown)
	r.s.noteRace(udpMetadata("slow.example", 443), nodeWon)
	r.settle(t, "slow.example")
	if rec, ok := r.s.store.Lookup("slow.example"); ok {
		t.Fatalf("one lost race became a verdict: %+v", rec)
	}
}

func TestNodeWinIsConfirmedByTheProbe(t *testing.T) {
	r := newLearnRig(t, verdict.Proxy)
	r.s.noteRace(udpMetadata("blocked.example", 443), nodeWon)
	r.settle(t, "blocked.example")
	rec, ok := r.s.store.Lookup("blocked.example")
	if !ok || rec.Decision != verdict.Proxy || rec.Unverified {
		t.Fatalf("got %+v, ok=%v", rec, ok)
	}
}

func TestNodeWinIsOverruledByTheProbe(t *testing.T) {
	r := newLearnRig(t, verdict.Direct)
	r.s.noteRace(udpMetadata("fine.example", 443), nodeWon)
	r.settle(t, "fine.example")
	rec, ok := r.s.store.Lookup("fine.example")
	if !ok || rec.Decision != verdict.Direct {
		t.Fatalf("got %+v, ok=%v", rec, ok)
	}
}

func TestRepeatedFallbacksDoNotLearnProxyWithoutConfirmation(t *testing.T) {
	r := newLearnRig(t, verdict.Unknown)
	meta := udpMetadata("mute.example", 443)
	for range 4 {
		r.s.noteRace(meta, nodeWon)
		r.settle(t, "mute.example")
		r.clock = r.clock.Add(16 * time.Second)
	}
	if rec, ok := r.s.store.Lookup("mute.example"); ok {
		t.Fatalf("saved a VPN verdict without confirmation: %+v", rec)
	}
}

func TestBareAddressFallbackDoesNotLearnProxy(t *testing.T) {
	r := newLearnRig(t, verdict.Proxy)
	addr := netip.MustParseAddr("203.0.113.9")
	meta := adapter.InboundContext{Destination: M.SocksaddrFrom(addr, 443)}
	for range 4 {
		r.s.noteRace(meta, nodeWon)
		r.clock = r.clock.Add(16 * time.Second)
	}
	if rec, ok := r.s.store.LookupIP(addr); ok {
		t.Fatalf("saved a VPN verdict for an unverified IP: %+v", rec)
	}
	if r.probes.Load() != 0 {
		t.Fatal("a bare address cannot be probed")
	}
}

func TestUnprovenRaceTeachesNothing(t *testing.T) {
	r := newLearnRig(t, verdict.Proxy)
	r.s.noteRace(udpMetadata("handover.example", 443), raceResult{ViaProxy: true, Unproven: true})
	time.Sleep(20 * time.Millisecond)
	if r.probes.Load() != 0 {
		t.Fatal("a handover started a probe")
	}
	if _, ok := r.s.store.Lookup("handover.example"); ok {
		t.Fatal("a handover wrote a verdict")
	}
}
