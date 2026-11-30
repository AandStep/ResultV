package proxy

import (
	"context"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"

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

func TestHTTPSDirectFirstBytesDoNotBecomeAVerdict(t *testing.T) {
	r := newLearnRig(t, verdict.Unknown)
	meta := udpMetadata("partial.example", 443)
	r.s.noteRace(meta, directWon)
	r.settle(t, "partial.example")
	if rec, ok := r.s.store.Lookup("partial.example"); ok {
		t.Fatalf("the direct path taught a verdict without a usable HTTPS response: %+v", rec)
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
