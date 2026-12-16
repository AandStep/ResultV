package hysteria2

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sagernet/quic-go"
	M "github.com/sagernet/sing/common/metadata"
)

func newTestClientConn(closeIdle *atomic.Bool, openFn func() (*quic.Stream, error)) *clientQUICConnection {
	return &clientQUICConnection{
		connDone:     make(chan struct{}),
		udpConnMap:   make(map[uint32]*udpPacketConn),
		closeIdle:    closeIdle,
		openStreamFn: openFn,
	}
}

func TestDialConnRetriesOnceWhenStaleConnIdleTimesOut(t *testing.T) {
	client := &Client{ctx: context.Background()}
	staleConn := newTestClientConn(&client.closeIdle, func() (*quic.Stream, error) {
		return nil, &quic.IdleTimeoutError{}
	})
	freshStream := &quic.Stream{}
	freshConn := newTestClientConn(&client.closeIdle, func() (*quic.Stream, error) {
		return freshStream, nil
	})
	client.conn = staleConn

	var redials atomic.Int32
	client.offerNewFn = func(ctx context.Context) (*clientQUICConnection, error) {
		redials.Add(1)
		return freshConn, nil
	}

	got, err := client.DialConn(context.Background(), M.ParseSocksaddr("cp.cloudflare.com:80"))
	if err != nil {
		t.Fatalf("DialConn failed: %v", err)
	}
	if redials.Load() != 1 {
		t.Fatalf("redials = %d, want 1", redials.Load())
	}
	if staleConn.active() {
		t.Fatalf("stale connection was not marked closed")
	}
	cc, ok := got.(*clientConn)
	if !ok || cc.parent != freshConn || cc.Stream != freshStream {
		t.Fatalf("returned unexpected conn: %#v", got)
	}
}

func TestDialConnDoesNotCloseOnStreamLimitReached(t *testing.T) {
	client := &Client{ctx: context.Background()}
	liveConn := newTestClientConn(&client.closeIdle, func() (*quic.Stream, error) {
		return nil, &quic.StreamLimitReachedError{}
	})
	client.conn = liveConn

	var redials atomic.Int32
	client.offerNewFn = func(ctx context.Context) (*clientQUICConnection, error) {
		redials.Add(1)
		return nil, errors.New("unexpected redial")
	}

	_, err := client.DialConn(context.Background(), M.ParseSocksaddr("cp.cloudflare.com:80"))
	var limitErr *quic.StreamLimitReachedError
	if !errors.As(err, &limitErr) {
		t.Fatalf("err = %v, want StreamLimitReachedError", err)
	}
	if redials.Load() != 0 {
		t.Fatalf("redials = %d, want 0", redials.Load())
	}
	if !liveConn.active() {
		t.Fatalf("live connection was closed on StreamLimitReachedError")
	}
}

func TestDialConnStopsAfterSingleRetry(t *testing.T) {
	client := &Client{ctx: context.Background()}
	staleConn := newTestClientConn(&client.closeIdle, func() (*quic.Stream, error) {
		return nil, &quic.IdleTimeoutError{}
	})
	client.conn = staleConn

	var redials atomic.Int32
	client.offerNewFn = func(ctx context.Context) (*clientQUICConnection, error) {
		redials.Add(1)
		return newTestClientConn(&client.closeIdle, func() (*quic.Stream, error) {
			return nil, &quic.IdleTimeoutError{}
		}), nil
	}

	_, err := client.DialConn(context.Background(), M.ParseSocksaddr("cp.cloudflare.com:80"))
	var idleErr *quic.IdleTimeoutError
	if !errors.As(err, &idleErr) {
		t.Fatalf("err = %v, want IdleTimeoutError", err)
	}
	if redials.Load() != 1 {
		t.Fatalf("redials = %d, want 1", redials.Load())
	}
}
