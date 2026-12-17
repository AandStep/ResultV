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
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"resultproxy-wails/internal/verdict"
)

// probeOutcome is one observation of a host: what happened when we asked it a
// question ourselves, rather than what we inferred from someone else's traffic.
type probeOutcome struct {
	Err             error
	Status          int
	Location        string
	Bytes           int64
	Elapsed         time.Duration
	ContentType     string
	Sampled         bool
	ContentUnusable bool
	Assets          map[string]webAssetPaths
}

func (o probeOutcome) reachable() bool { return o.Status > 0 }

func (o probeOutcome) usable() bool {
	return o.Err == nil && !o.ContentUnusable && o.Status >= 200 && o.Status < 300
}

func (o probeOutcome) failsDirect() bool { return o.Err != nil || looksLikeRegionBlock(o) }

// regionBlockMarkers are the paths and hosts services redirect a censored
// region to. Kept as substrings because the exact URL differs per service and
// per week; the shape does not.
var regionBlockMarkers = []string{
	"unavailable-in-region",
	"unavailable_in_region",
	"not-available-in-your-country",
	"region-block",
	"geo-block",
	"geoblock",
}

// looksLikeRegionBlock reports whether a reachable answer is a wall rather than
// a page. 403 and 451 say it outright; a redirect has to be read, because an
// ordinary 301 to www is not a wall.
func looksLikeRegionBlock(o probeOutcome) bool {
	if !o.reachable() {
		return false
	}
	if o.Status == 403 || o.Status == 451 {
		return true
	}
	if o.Status < 300 || o.Status >= 400 {
		return false
	}
	loc := strings.ToLower(o.Location)
	for _, marker := range regionBlockMarkers {
		if strings.Contains(loc, marker) {
			return true
		}
	}
	return false
}

// classifyProbe turns two observations into a verdict.
//
// A VPN verdict requires a usable response from the node. A transport error,
// HTTP error page or region wall on the VPN path cannot confirm the block.
func classifyProbe(direct, viaNode probeOutcome) verdict.Decision {
	if !viaNode.reachable() {
		return verdict.Unknown
	}
	if direct.failsDirect() || direct.ContentUnusable {
		if viaNode.usable() {
			return verdict.Proxy
		}
		return verdict.Unknown
	}
	if !direct.usable() {
		return verdict.Unknown
	}
	return verdict.Direct
}

type probeDialContext func(context.Context, string, string) (net.Conn, error)

// probeFetch performs one observation using the dialer for the chosen path.
//
// Declared as a var so tests can hand the classifier synthetic outcomes without
// opening a socket — the same seam autoprobe.go already uses for
// autoProbeLookupIPAddr.
var probeFetch = func(ctx context.Context, url string, viaNode bool, dial probeDialContext) probeOutcome {
	return fetchHTTPSProbe(ctx, url, viaNode, dial, false)
}

const (
	probeSampleLimit    = 64 * 1024
	probeAssetScanLimit = 256 * 1024
)

func readProbeBody(body io.Reader, contentType, host string, collectAssets bool) (int64, map[string]webAssetPaths, error) {
	if collectAssets && mediaType(contentType) == "text/html" {
		sample := io.LimitReader(body, probeAssetScanLimit+1)
		var page bytes.Buffer
		n, err := io.Copy(&page, sample)
		if err != nil {
			return n, nil, err
		}
		return n, webAssetsInPage(page.Bytes()[:min(page.Len(), probeAssetScanLimit)], host), nil
	}
	sample := io.LimitReader(body, probeSampleLimit+1)
	n, err := io.Copy(io.Discard, sample)
	return n, nil, err
}

func fetchHTTPSProbe(ctx context.Context, url string, viaNode bool, dial probeDialContext, collectAssets bool) probeOutcome {
	transport := &http.Transport{
		// Never reuse a connection that may have been opened over the other
		// path: the whole measurement is about which path was used.
		DisableKeepAlives: true,
		// Count raw wire bytes on the direct path so a 16 KB TSPU throttle
		// cannot hide behind gzip compression. Through the VPN node we only
		// need a usable 2xx response, so allowing gzip cuts mobile probe time.
		DisableCompression: !viaNode,
		DialContext:        dial,
	}
	if !viaNode && transport.DialContext == nil {
		transport.DialContext = probeDirectDial
	}
	if viaNode && dial == nil {
		port := probeInboundPort()
		if port == 0 {
			// Measuring the direct path twice and calling it a comparison is
			// worse than not measuring at all.
			return probeOutcome{Err: errors.New("probe inbound is not up")}
		}
		proxyURL, err := neturl.Parse("http://127.0.0.1:" + strconv.Itoa(port))
		if err != nil {
			return probeOutcome{Err: err}
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	client := &http.Client{
		Transport: transport,
		// A redirect is the answer, not a step towards it: following it would
		// turn a region wall into a 200 from the wall's own page.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return probeOutcome{Err: err}
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return probeOutcome{Err: err, Elapsed: time.Since(start)}
	}
	defer resp.Body.Close()
	// Redirects and HTTP errors are classified from the headers. A successful
	// status also needs a readable page sample: a path can stall after a 200.
	var n int64
	var assets map[string]webAssetPaths
	contentType := resp.Header.Get("Content-Type")
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		n, assets, err = readProbeBody(resp.Body, contentType, req.URL.Hostname(), collectAssets)
	}
	return probeOutcome{
		Err:         err,
		Status:      resp.StatusCode,
		Location:    resp.Header.Get("Location"),
		Bytes:       n,
		Sampled:     n > probeSampleLimit,
		Elapsed:     time.Since(start),
		ContentType: contentType,
		Assets:      assets,
	}
}

// probeDirectDial открывает прямую половину пробы.
//
// На Android это обычный дозвон, и этого достаточно: приложение исключено из
// собственного VPN (BoxModule.tryDisallow), поэтому сокет нашего процесса и так
// не заходит в TUN. Ни разбора фейкового адреса, ни привязки к LAN-адресу — на
// ПК то и другое существует из-за FakeIP, которого здесь нет (спека §7.5).
//
// Оставлено переменной ради тестов, как и probeFetch.
var probeDirectDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: probeDirectDialTimeout}
	return d.DialContext(ctx, network, addr)
}

// probeDirectDialTimeout matches the ping probes: five seconds is already long
// enough to tell a black hole from a slow server.
const probeDirectDialTimeout = 5 * time.Second

// probeInboundPortValue — порт loopback-инбаунда, через который ходит половина
// «через узел». Ставит его реле на старте: до него инбаунда не существует, а
// проба, померившая прямой путь дважды, хуже непомеренной.
var probeInboundPortValue atomic.Int32

func setProbeInboundPort(port int) { probeInboundPortValue.Store(int32(port)) }

func probeInboundPort() int { return int(probeInboundPortValue.Load()) }
