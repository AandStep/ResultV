/*
 * Copyright (C) 2026 ResultV
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

package proxy

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"strings"
	"time"

	"resultproxy-wails/internal/config"
)

const cascadeStage = "cascade_https"

// Visible rows carry the subscription label in Name. Hidden balancer
// members carry it in AutoGroup and can have opaque outbound names.
func isCascadeEntry(e config.ProxyEntry) bool {
	if !strings.EqualFold(e.Type, "VLESS") && !strings.EqualFold(e.Type, "HYSTERIA2") {
		return false
	}
	for _, name := range []string{e.Name, e.AutoGroup} {
		for _, word := range strings.Fields(name) {
			if strings.EqualFold(word, "Каскад") || strings.EqualFold(word, "Cascade") {
				return true
			}
		}
	}
	return false
}

// PingConfigFromEntry keeps the same credentials and cascade detection for the list and AUTO.
func PingConfigFromEntry(e config.ProxyEntry) ProxyConfig {
	return ProxyConfig{ID: e.ID, IP: e.IP, Port: e.Port, Type: e.Type, Username: e.Username, Password: e.Password,
		URI: e.URI, Extra: e.Extra, SubscriptionURL: e.SubscriptionURL, cascadePing: isCascadeEntry(e)}
}

func measureCascade(parent context.Context, node ProxyConfig, bind string, timeout time.Duration) PingResultDTO {
	select {
	case pingEngineSem <- struct{}{}:
		defer func() { <-pingEngineSem }()
	case <-parent.Done():
		return PingResultDTO{CheckType: cascadeStage, Reason: "canceled"}
	}
	return measureCascadeImmediate(parent, node, bind, timeout)
}

func measureCascadeImmediate(parent context.Context, node ProxyConfig, bind string, timeout time.Duration) PingResultDTO {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	ms, ok, reason := cascadeProbe(ctx, node, bind)
	return PingResultDTO{LatencyMs: ms, Reachable: ok, Reason: reason, CheckType: cascadeStage}
}

var cascadeProbe = func(ctx context.Context, node ProxyConfig, bind string) (int64, bool, string) {
	return withPingTransport(ctx, node, bind, func(t *http.Transport) (int64, bool, string) {
		return warmPing(ctx, t, config.DefaultPingTestURL)
	})
}

// Only time an exchange on a reused TLS connection. A reconnect (including
// an automatic retry by net/http) must never be reported as a warm RTT.
func warmPing(ctx context.Context, t *http.Transport, target string) (int64, bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		return 0, false, "bad_test_url"
	}
	return fetchPing(ctx, func() (time.Duration, bool, string) {
		var start time.Time
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			start = time.Time{}
			if info.Reused {
				start = time.Now()
			}
		}}
		resp, err := t.RoundTrip(req.Clone(httptrace.WithClientTrace(ctx, trace)))
		end := time.Now()
		if resp != nil {
			resp.Body.Close()
		}
		if ok, reason := classifyPingFetch(resp, err); !ok {
			return 0, false, reason
		}
		if start.IsZero() {
			return 0, false, "connection_not_reused"
		}
		return end.Sub(start), true, ""
	})
}
