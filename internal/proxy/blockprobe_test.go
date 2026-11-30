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
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"resultproxy-wails/internal/verdict"
)

func TestProbeRequiresAReadableSuccessBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/truncated":
			w.Header().Set("Content-Length", "100000")
			_, _ = io.WriteString(w, strings.Repeat("a", 3150))
		case "/compressed":
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", "100000")
			body := gzip.NewWriter(w)
			_, _ = io.WriteString(body, strings.Repeat("a", 128*1024))
			_ = body.Close()
		case "/large":
			_, _ = io.WriteString(w, strings.Repeat("a", 128*1024))
		default:
			_, _ = io.WriteString(w, "ok")
		}
	}))
	t.Cleanup(server.Close)

	dial := (&net.Dialer{}).DialContext
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	partial := probeFetch(ctx, server.URL+"/truncated", false, dial)
	compressed := probeFetch(ctx, server.URL+"/compressed", false, dial)
	short := probeFetch(ctx, server.URL+"/short", false, dial)
	large := probeFetch(ctx, server.URL+"/large", false, dial)
	if partial.Status != 200 || partial.Bytes != 3150 || !errors.Is(partial.Err, io.ErrUnexpectedEOF) {
		t.Errorf("the probe accepted an incomplete HTTP 200: %+v", partial)
	}
	if compressed.Status != 200 || compressed.Bytes <= 0 || compressed.Bytes >= 3150 || !errors.Is(compressed.Err, io.ErrUnexpectedEOF) {
		t.Errorf("the probe accepted an incomplete gzip response: %+v", compressed)
	}
	if !short.reachable() || short.Bytes != 2 {
		t.Errorf("the probe rejected a complete small response: %+v", short)
	}
	if !large.reachable() || large.Bytes != 64*1024 {
		t.Errorf("the probe did not finish after the bounded sample: %+v", large)
	}
	if got := classifyProbe(partial, large); got != verdict.Proxy {
		t.Errorf("truncated direct response with a usable VPN path: got %v, want proxy", got)
	}
	if got := classifyProbe(partial, partial); got != verdict.Unknown {
		t.Errorf("truncated responses on both paths: got %v, want unknown", got)
	}
}

func ok200() probeOutcome {
	return probeOutcome{Status: 200, Bytes: 4096, Elapsed: 300 * time.Millisecond}
}

// Measured 2026-09-10: instagram.com answers a Russian address with nothing at
// all — dial tcp 157.240.205.174:443: i/o timeout after ten seconds.
func TestBlackholeDirectMeansBlocked(t *testing.T) {
	direct := probeOutcome{Err: errors.New("dial tcp 157.240.205.174:443: i/o timeout"), Elapsed: 10 * time.Second}
	if got := classifyProbe(direct, ok200()); got != verdict.Proxy {
		t.Fatalf("got %v, want proxy", got)
	}
}

// Measured 2026-09-10: claude.ai answers a Russian address with 302 to
// claude.com/app-unavailable-in-region over a perfectly healthy TCP connection.
func TestRegionRedirectMeansBlocked(t *testing.T) {
	direct := probeOutcome{Status: 302, Location: "https://claude.com/app-unavailable-in-region", Elapsed: 407 * time.Millisecond}
	if got := classifyProbe(direct, ok200()); got != verdict.Proxy {
		t.Fatalf("got %v, want proxy", got)
	}
}

func TestForbiddenAndUnavailableForLegalReasonsMeanBlocked(t *testing.T) {
	for _, status := range []int{403, 451} {
		direct := probeOutcome{Status: status, Elapsed: 200 * time.Millisecond}
		if got := classifyProbe(direct, ok200()); got != verdict.Proxy {
			t.Fatalf("status %d: got %v, want proxy", status, got)
		}
	}
}

// Anti-bot challenges and CDN roots answer a plain GET with 403 whichever path
// it takes. The node seeing the same wall proves the wall is the site's own.
func TestWallOnBothPathsIsNotABlock(t *testing.T) {
	walls := []probeOutcome{
		{Status: 403, Elapsed: 200 * time.Millisecond},
		{Status: 451, Elapsed: 200 * time.Millisecond},
		{Status: 302, Location: "https://example.com/unavailable-in-region", Elapsed: 200 * time.Millisecond},
	}
	for _, direct := range walls {
		for _, viaNode := range walls {
			if got := classifyProbe(direct, viaNode); got != verdict.Direct {
				t.Fatalf("direct %d, node %d: got %v, want direct", direct.Status, viaNode.Status, got)
			}
		}
	}
}

func TestHealthyDirectMeansDirect(t *testing.T) {
	if got := classifyProbe(ok200(), ok200()); got != verdict.Direct {
		t.Fatalf("got %v, want direct", got)
	}
}

// If the node is dead too, the probe learned nothing about censorship — it
// learned that the probe is broken. Writing "blocked" here is how a flaky
// minute turns into a week of wrong routing.
func TestBothSidesFailingTeachesNothing(t *testing.T) {
	dead := probeOutcome{Err: errors.New("i/o timeout")}
	if got := classifyProbe(dead, dead); got != verdict.Unknown {
		t.Fatalf("got %v, want unknown", got)
	}
}

func TestNodeErrorPageCannotConfirmVPNRoute(t *testing.T) {
	direct := probeOutcome{Err: errors.New("i/o timeout")}
	for _, node := range []probeOutcome{
		{Status: 403},
		{Status: 404},
		{Status: 429},
		{Status: 502},
		{Status: 302, Location: "https://example.com/unavailable-in-region"},
	} {
		if got := classifyProbe(direct, node); got != verdict.Unknown {
			t.Errorf("node HTTP %d wrote verdict %v, want unknown", node.Status, got)
		}
	}
	if got := classifyProbe(probeOutcome{Status: 451}, probeOutcome{Status: 502}); got != verdict.Unknown {
		t.Errorf("failed node response turned a region wall into a VPN verdict: %v", got)
	}
}

// A redirect to the same site is ordinary web plumbing, not a region wall.
func TestOrdinaryRedirectIsNotABlock(t *testing.T) {
	direct := probeOutcome{Status: 301, Location: "https://www.example.com/", Elapsed: 120 * time.Millisecond}
	if got := classifyProbe(direct, ok200()); got != verdict.Direct {
		t.Fatalf("got %v, want direct", got)
	}
}

// The node failing while direct works says the node is having a bad minute.
// It is not evidence about the direct path, so it must not be recorded.
func TestNodeFailureAloneTeachesNothing(t *testing.T) {
	viaNode := probeOutcome{Err: errors.New("connection reset by peer")}
	if got := classifyProbe(ok200(), viaNode); got != verdict.Unknown {
		t.Fatalf("got %v, want unknown", got)
	}
}
