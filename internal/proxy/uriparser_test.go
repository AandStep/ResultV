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
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"resultproxy-wails/internal/config"
)

func TestVLESSURIEmbeddedExtraAndOutboundXHTTP(t *testing.T) {
	q := url.Values{}
	q.Set("type", "xhttp")
	q.Set("path", "/xhttp/h3")
	q.Set("host", "cdn.example")
	q.Set("security", "tls")
	q.Set("sni", "example.com")
	q.Set("mode", "stream-one")
	q.Set("method", "POST")
	q.Set("extra", `{"xPaddingBytes":"200-800","headers":{"Referer":"https://ref.example/"}}`)

	line := "vless://af815621-b245-4149-89da-dd184cfc4b3d@example.com:443?" + q.Encode()

	entry, err := ParseProxyURI(line)
	if err != nil {
		t.Fatal(err)
	}

	var ex map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &ex); err != nil {
		t.Fatal(err)
	}
	if got := stringFromExtraValue(ex["x_padding_bytes"]); got != "200-800" {
		t.Fatalf("x_padding_bytes: got %q", got)
	}
	h, ok := ex["headers"].(map[string]interface{})
	if !ok || stringFromExtraValue(h["Referer"]) != "https://ref.example/" {
		t.Fatalf("headers: %+v", ex["headers"])
	}
	if stringFromExtraValue(ex["method"]) != "POST" {
		t.Fatalf("method: %v", ex["method"])
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:    entry.IP,
		Port:  entry.Port,
		Type:  entry.Type,
		Extra: entry.Extra,
	})
	tr := out.Transport
	if tr == nil || tr.Type != "xhttp" {
		t.Fatalf("transport: %+v", tr)
	}
	if tr.Path != "/xhttp/h3" || tr.Host != "cdn.example" || tr.Mode != "stream-one" {
		t.Fatalf("transport fields: %+v", tr)
	}
	if tr.UplinkHTTPMethod != "POST" {
		t.Fatalf("UplinkHTTPMethod: %q", tr.UplinkHTTPMethod)
	}
	if tr.XPaddingBytes != "200-800" {
		t.Fatalf("XPaddingBytes: %q", tr.XPaddingBytes)
	}
	if tr.Headers == nil || tr.Headers["Referer"] != "https://ref.example/" {
		t.Fatalf("Headers: %+v", tr.Headers)
	}
}

// TestVLESSURIEmbeddedExtraOnlyCarriesPathAndHost: path/host/sni supplied only
// via ?extra={...}, with no same-named query params, must still reach the
// built outbound. The old code's unconditional `extra["path"] = params.Get("path")`
// (and the same for host/sni/...) stomped these with "" whenever the query
// itself did not repeat them.
func TestVLESSURIEmbeddedExtraOnlyCarriesPathAndHost(t *testing.T) {
	q := url.Values{}
	q.Set("type", "xhttp")
	q.Set("security", "tls")
	q.Set("extra", `{"path":"/api","host":"cdn.example.com","sni":"a.example.com"}`)
	line := "vless://af815621-b245-4149-89da-dd184cfc4b3d@example.com:443?" + q.Encode()

	entry, err := ParseProxyURI(line)
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatal(err)
	}
	if extra["path"] != "/api" {
		t.Fatalf("path: %v", extra["path"])
	}
	if extra["host"] != "cdn.example.com" {
		t.Fatalf("host: %v", extra["host"])
	}
	if extra["sni"] != "a.example.com" {
		t.Fatalf("sni: %v", extra["sni"])
	}

	out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Extra: entry.Extra})
	if out.Transport == nil || out.Transport.Path != "/api" || out.Transport.Host != "cdn.example.com" {
		t.Fatalf("transport: %+v", out.Transport)
	}
}

// TestVLESSURIQueryWinsOverEmbeddedExtra: when a key appears in both the query
// and ?extra={...}, the query value must win.
func TestVLESSURIQueryWinsOverEmbeddedExtra(t *testing.T) {
	q := url.Values{}
	q.Set("type", "xhttp")
	q.Set("security", "tls")
	q.Set("host", "query.example.com")
	q.Set("extra", `{"host":"embedded.example.com"}`)
	line := "vless://af815621-b245-4149-89da-dd184cfc4b3d@example.com:443?" + q.Encode()

	entry, err := ParseProxyURI(line)
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatal(err)
	}
	if extra["host"] != "query.example.com" {
		t.Fatalf("host: %v, want the query value to win", extra["host"])
	}
}

// TestVLESSURIEmbeddedExtraSecurityNotOverwrittenByDefault is the P0 case: a
// reality node whose security only lives in ?extra={...} (no security= in the
// query) must keep reality, not silently collapse to the "none" default —
// which is exactly what the old unconditional `extra["security"] = paramOr(...)`
// did.
func TestVLESSURIEmbeddedExtraSecurityNotOverwrittenByDefault(t *testing.T) {
	q := url.Values{}
	q.Set("type", "xhttp")
	q.Set("extra", `{"security":"reality","pbk":"lCQjfUSO29QFSrFrbIyHPfaSQzjIWRg7lMhaPStUzAA"}`)
	line := "vless://af815621-b245-4149-89da-dd184cfc4b3d@example.com:443?" + q.Encode()

	entry, err := ParseProxyURI(line)
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatal(err)
	}
	if extra["security"] != "reality" {
		t.Fatalf("security collapsed to %v, want reality", extra["security"])
	}

	out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Extra: entry.Extra})
	if out.TLS == nil || out.TLS.Reality == nil || !out.TLS.Reality.Enabled {
		t.Fatalf("reality not built: %+v", out.TLS)
	}
}

// TestVLESSURIWithoutExtraStillParses is the regression guard: a link with no
// ?extra= at all must still build exactly as before.
func TestVLESSURIWithoutExtraStillParses(t *testing.T) {
	line := "vless://af815621-b245-4149-89da-dd184cfc4b3d@example.com:443?type=tcp&security=none#plain"
	entry, err := ParseProxyURI(line)
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatal(err)
	}
	if extra["network"] != "tcp" || extra["security"] != "none" {
		t.Fatalf("extra: %+v", extra)
	}
	out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Extra: entry.Extra})
	if out.Transport != nil {
		t.Fatalf("expected nil transport for plain tcp, got %+v", out.Transport)
	}
	if out.TLS != nil {
		t.Fatalf("expected nil tls for security=none, got %+v", out.TLS)
	}
}

func TestXHTTPOmitPaddingWhenAbsent(t *testing.T) {
	q := url.Values{}
	q.Set("type", "xhttp")
	q.Set("path", "/p")
	q.Set("security", "none")
	line := "vless://af815621-b245-4149-89da-dd184cfc4b3d@example.com:80?" + q.Encode()
	entry, err := ParseProxyURI(line)
	if err != nil {
		t.Fatal(err)
	}
	out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Extra: entry.Extra})

	if out.Transport == nil {
		t.Fatal("expected transport")
	}
	if out.Transport.XPaddingBytes != "100-1000" {
		t.Fatalf("expected default XPaddingBytes '100-1000' when absent, got %q", out.Transport.XPaddingBytes)
	}
}

func TestXHTTPPassthroughXmuxScNoGRPC(t *testing.T) {
	extra := map[string]interface{}{
		"uuid":     "af815621-b245-4149-89da-dd184cfc4b3d",
		"network":  "xhttp",
		"security": "tls",
		"path":     "/x",
		"host":     "cdn",
		"sni":      "cdn",
		"xmux": map[string]interface{}{
			"maxConcurrency":   "10-20",
			"hKeepAlivePeriod": float64(30),
		},
		"scMaxEachPostBytes": "100-200",
		"noGRPCHeader":       true,
	}
	raw, err := json.Marshal(extra)
	if err != nil {
		t.Fatal(err)
	}
	out := buildProxyOutbound(ProxyConfig{IP: "example.com", Port: 443, Type: "VLESS", Extra: raw})
	tr := out.Transport
	if tr == nil || tr.Type != "xhttp" {
		t.Fatalf("transport: %+v", tr)
	}
	if tr.Xmux == nil {
		t.Fatal("expected xmux JSON")
	}
	var xmux map[string]interface{}
	if err := json.Unmarshal(tr.Xmux, &xmux); err != nil {
		t.Fatal(err)
	}
	if xmux["max_concurrency"] != "10-20" || xmux["h_keep_alive_period"] != float64(30) {
		t.Fatalf("xmux: %+v", xmux)
	}
	if tr.NoGRPCHeader == nil || !*tr.NoGRPCHeader {
		t.Fatal("no_grpc_header")
	}
	if tr.ScMaxEachPostBytes == nil {
		t.Fatal("sc_max_each_post_bytes")
	}
}

// TestXHTTPInjectsConservativeXmuxDefaults verifies that when a subscription
// does not specify xmux fields, we inject defaults that bound connection
// lifetime/reuse to prevent v2rayxhttp HTTP/2 stream buffer accumulation
// over long sessions (the pprof-confirmed cause of multi-hour browser lag).
func TestXHTTPInjectsConservativeXmuxDefaults(t *testing.T) {
	extra := map[string]interface{}{
		"uuid":     "af815621-b245-4149-89da-dd184cfc4b3d",
		"network":  "xhttp",
		"security": "tls",
		"path":     "/x",
		"host":     "cdn",
	}
	raw, err := json.Marshal(extra)
	if err != nil {
		t.Fatal(err)
	}
	out := buildProxyOutbound(ProxyConfig{IP: "example.com", Port: 443, Type: "VLESS", Extra: raw})
	tr := out.Transport
	if tr == nil || tr.Type != "xhttp" {
		t.Fatalf("transport: %+v", tr)
	}
	if tr.Xmux == nil {
		t.Fatal("expected xmux defaults to be injected when extra has no xmux")
	}
	var xmux map[string]interface{}
	if err := json.Unmarshal(tr.Xmux, &xmux); err != nil {
		t.Fatal(err)
	}
	if xmux["max_concurrency"] == nil {
		t.Errorf("expected default max_concurrency, got %v", xmux)
	}
	if xmux["c_max_reuse_times"] == nil {
		t.Errorf("expected default c_max_reuse_times, got %v", xmux)
	}
	if xmux["h_max_reusable_secs"] == nil {
		t.Errorf("expected default h_max_reusable_secs, got %v", xmux)
	}
}

// TestXHTTPUserXmuxOverridesDefaults verifies that user-supplied xmux values
// take precedence over our conservative defaults — we never silently
// override what the subscription explicitly configured.
func TestXHTTPUserXmuxOverridesDefaults(t *testing.T) {
	extra := map[string]interface{}{
		"uuid":    "af815621-b245-4149-89da-dd184cfc4b3d",
		"network": "xhttp",
		"path":    "/x",
		"xmux": map[string]interface{}{
			"maxConcurrency":   float64(64),
			"hMaxReusableSecs": float64(900),
		},
	}
	raw, _ := json.Marshal(extra)
	out := buildProxyOutbound(ProxyConfig{IP: "example.com", Port: 443, Type: "VLESS", Extra: raw})
	tr := out.Transport
	if tr == nil || tr.Xmux == nil {
		t.Fatal("xmux missing")
	}
	var xmux map[string]interface{}
	if err := json.Unmarshal(tr.Xmux, &xmux); err != nil {
		t.Fatal(err)
	}
	if xmux["max_concurrency"] != float64(64) {
		t.Errorf("user max_concurrency lost: got %v", xmux["max_concurrency"])
	}
	if xmux["h_max_reusable_secs"] != float64(900) {
		t.Errorf("user h_max_reusable_secs lost: got %v", xmux["h_max_reusable_secs"])
	}
	if xmux["c_max_reuse_times"] == nil {
		t.Errorf("expected unspecified key c_max_reuse_times to retain default, got nil")
	}
}

func TestParseSubscriptionFlatVLESS(t *testing.T) {
	const body = `[{"remarks":"EU","routing":{"balancers":[{"tag":"bal","selector":["edge"]}]},
		"outbounds":[{"protocol":"vless","tag":"edge-1",
			"settings":{"address":"eu.example","port":443,"id":"example-id","flow":"xtls-rprx-vision","encryption":"none","level":0},
			"streamSettings":{"network":"tcp","security":"reality","realitySettings":{"serverName":"sni.example","publicKey":"key","shortId":"ab12"}}},
			{"protocol":"freedom"},{"protocol":"blackhole"}]}]`
	for _, input := range []string{body, base64.StdEncoding.EncodeToString([]byte(body))} {
		entries, err := ParseSubscriptionBody(input)
		if err != nil || len(entries) != 1 {
			t.Fatalf("flat VLESS: got %d entries, err %v", len(entries), err)
		}
		e := entries[0]
		if e.Type != "VLESS" || e.IP != "eu.example" || e.Port != 443 || e.Name != "EU" || e.AutoGroup != "EU" {
			t.Fatalf("wrong endpoint or group: %+v", e)
		}
		var extra map[string]any
		if err := json.Unmarshal(e.Extra, &extra); err != nil {
			t.Fatal(err)
		}
		if extra["uuid"] != "example-id" || extra["flow"] != "xtls-rprx-vision" || extra["encryption"] != "none" ||
			extra["security"] != "reality" || extra["sni"] != "sni.example" || extra["pbk"] != "key" || extra["sid"] != "ab12" {
			t.Fatalf("incorrect VLESS/Reality options: %v", extra)
		}
	}
}

func TestParseSubscriptionFlatVLESSValidation(t *testing.T) {
	const body = `{"outbounds":[
		{"protocol":"vless","settings":{"address":"flat.example","port":"443","id":"one"}},
		{"protocol":"vless","settings":{"address":"missing.example","port":443}},
		{"protocol":"vless","settings":{"address":"empty.example","port":443,"id":" "}},
		{"protocol":"vless","settings":{"address":"bad.example","port":65536,"id":"bad"}},
		{"protocol":"vless","settings":{"address":"partial.example","port":443.5,"id":"bad"}},
		{"protocol":"vless","settings":{"address":"invalid.example","port":443,"id":{}}},
		{"protocol":"vless","settings":{"address":"shadow.example","port":443,"id":"flat","vnext":[
			{"address":"nested.example","port":8443,"users":[{"id":"nested"}]}]}},
		{"protocol":"vmess","settings":{"address":"vmess.example","port":443,"id":"other"}}
	]}`
	entries, err := ParseSubscriptionBody(body)
	if err != nil || len(entries) != 2 || entries[0].IP != "flat.example" || entries[0].Port != 443 ||
		entries[1].IP != "nested.example" || !strings.Contains(string(entries[1].Extra), `"uuid":"nested"`) {
		t.Fatalf("unexpected entries: %+v, err %v", entries, err)
	}
}

func TestParseSubscriptionDirectXHTTPSettings(t *testing.T) {
	const body = `{"protocol":"vless","settings":{"vnext":[{"address":"node.example","port":443,"users":[{"id":"example-id"}]}]},
		"streamSettings":{"network":"xhttp","security":"tls","tlsSettings":{"serverName":"sni.example"},
			"xhttpSettings":{"path":"/api","host":"cdn.example","mode":"packet-up","uplinkHTTPMethod":"GET",
				"uplinkDataPlacement":"header","uplinkDataKey":"X-Data","uplinkChunkSize":"200-400",
				"xPaddingObfsMode":true,"xPaddingHeader":"X-Pad","xPaddingKey":"pad","xPaddingPlacement":"header",
				"xPaddingMethod":"tokenish","xPaddingBytes":"100-300","xmux":{"maxConcurrency":"2-4"},
				"uuid":"ignored","security":"none","extra":{"xPaddingBytes":"200-500"}}}}`
	entries, err := ParseSubscriptionBody(body)
	if err != nil || len(entries) != 1 {
		t.Fatalf("got %d entries, err %v", len(entries), err)
	}
	e := entries[0]
	out := buildProxyOutbound(ProxyConfig{IP: e.IP, Port: e.Port, Type: e.Type, Extra: e.Extra})
	tr := out.Transport
	if out.UUID != "example-id" || out.TLS == nil || tr == nil || tr.Type != "xhttp" ||
		tr.UplinkHTTPMethod != "GET" || tr.UplinkDataPlacement != "header" || tr.UplinkDataKey != "X-Data" ||
		string(tr.UplinkChunkSize) != `"200-400"` || tr.XPaddingObfsMode == nil || !*tr.XPaddingObfsMode ||
		tr.XPaddingHeader != "X-Pad" || tr.XPaddingKey != "pad" || tr.XPaddingPlacement != "header" ||
		tr.XPaddingMethod != "tokenish" || tr.XPaddingBytes != "200-500" || !strings.Contains(string(tr.Xmux), "2-4") {
		t.Fatalf("wrong outbound: uuid=%q tls=%v transport=%+v", out.UUID, out.TLS, tr)
	}
}

func TestParseJSONOutboundXhttpSettingsVLESS(t *testing.T) {
	body := `[{"outbounds":[{"tag":"xhttp-node","protocol":"vless","settings":{"vnext":[{"address":"cdn.example.com","port":443,"users":[{"id":"af815621-b245-4149-89da-dd184cfc4b3d","encryption":"none","flow":""}]}]},"streamSettings":{"network":"xhttp","security":"tls","tlsSettings":{"serverName":"cdn.example.com","fingerprint":"chrome"},"xhttpSettings":{"path":"/api/v2","host":"cdn.example.com","mode":"stream-one","method":"POST","extra":{"xPaddingBytes":"200-800"}}}}],"remarks":"XHTTP Node"}]`
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	e := entries[0]
	if e.Type != "VLESS" {
		t.Fatalf("type: %s", e.Type)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(e.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["network"] != "xhttp" {
		t.Fatalf("network: %v", extra["network"])
	}
	if extra["path"] != "/api/v2" {
		t.Fatalf("path: %v", extra["path"])
	}
	if extra["host"] != "cdn.example.com" {
		t.Fatalf("host: %v", extra["host"])
	}
	if extra["mode"] != "stream-one" {
		t.Fatalf("mode: %v", extra["mode"])
	}
	if extra["method"] != "POST" {
		t.Fatalf("method: %v", extra["method"])
	}

	out := buildProxyOutbound(ProxyConfig{IP: e.IP, Port: e.Port, Type: e.Type, Extra: e.Extra})
	tr := out.Transport
	if tr == nil || tr.Type != "xhttp" {
		t.Fatalf("transport: %+v", tr)
	}
	if tr.Path != "/api/v2" {
		t.Fatalf("transport.Path: %q", tr.Path)
	}
	if tr.Host != "cdn.example.com" {
		t.Fatalf("transport.Host: %q", tr.Host)
	}
	if tr.Mode != "stream-one" {
		t.Fatalf("transport.Mode: %q", tr.Mode)
	}
	if tr.UplinkHTTPMethod != "POST" {
		t.Fatalf("transport.UplinkHTTPMethod: %q", tr.UplinkHTTPMethod)
	}
	if tr.XPaddingBytes != "200-800" {
		t.Fatalf("transport.XPaddingBytes: %q", tr.XPaddingBytes)
	}
}

func TestParseJSONOutboundXhttpSettingsTrojan(t *testing.T) {
	body := `[{"outbounds":[{"tag":"trojan-xhttp","protocol":"trojan","settings":{"servers":[{"address":"sv1.example.com","port":443,"password":"s3cr3t"}]},"streamSettings":{"network":"xhttp","security":"tls","tlsSettings":{"serverName":"sv1.example.com"},"xhttpSettings":{"path":"/trojan","host":"sv1.example.com","mode":"auto"}}}],"remarks":"Trojan XHTTP"}]`
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	e := entries[0]
	if e.Type != "TROJAN" {
		t.Fatalf("type: %s", e.Type)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(e.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["path"] != "/trojan" {
		t.Fatalf("path: %v", extra["path"])
	}
	if extra["mode"] != "auto" {
		t.Fatalf("mode: %v", extra["mode"])
	}
}

func TestParseJSONOutboundXhttpHostArray(t *testing.T) {
	body := `[{"outbounds":[{"tag":"xhttp-host-array","protocol":"vless","settings":{"vnext":[{"address":"1.2.3.4","port":80,"users":[{"id":"af815621-b245-4149-89da-dd184cfc4b3d","encryption":"none"}]}]},"streamSettings":{"network":"xhttp","security":"none","xhttpSettings":{"path":"/","host":["cdn.example.com","alt.example.com"]}}}],"remarks":"XHTTP Array Host"}]`
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entries[0].Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["host"] != "cdn.example.com" {
		t.Fatalf("host (from array): %v", extra["host"])
	}
}

func TestParseTrojanURIXhttpModeMethod(t *testing.T) {
	q := url.Values{}
	q.Set("network", "xhttp")
	q.Set("path", "/tr")
	q.Set("host", "edge.example.com")
	q.Set("mode", "stream-one")
	q.Set("method", "POST")
	q.Set("security", "tls")
	q.Set("sni", "edge.example.com")
	line := "trojan://pass123@edge.example.com:443?" + q.Encode() + "#TrojanXHTTP"
	entry, err := ParseProxyURI(line)
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatal(err)
	}
	if extra["mode"] != "stream-one" {
		t.Fatalf("mode: %v", extra["mode"])
	}
	if extra["method"] != "POST" {
		t.Fatalf("method: %v", extra["method"])
	}
	out := buildProxyOutbound(ProxyConfig{IP: entry.IP, Port: entry.Port, Type: entry.Type, Password: entry.Password, Extra: entry.Extra})
	tr := out.Transport
	if tr == nil || tr.Type != "xhttp" {
		t.Fatalf("transport: %+v", tr)
	}
	if tr.Mode != "stream-one" {
		t.Fatalf("transport.Mode: %q", tr.Mode)
	}
	if tr.UplinkHTTPMethod != "POST" {
		t.Fatalf("transport.UplinkHTTPMethod: %q", tr.UplinkHTTPMethod)
	}
}

func TestParseSubscriptionBodyJSONList(t *testing.T) {
	body := `[{"outbounds":[{"tag":"proxy","protocol":"vless","settings":{"vnext":[{"address":"api.flowwow.app","port":23356,"users":[{"id":"10f2edcd-9ce8-4e0f-b7f3-f0d580416e7f","encryption":"none","flow":""}]}]},"streamSettings":{"network":"grpc","grpcSettings":{"serviceName":"api","authority":"","mode":false},"security":"reality","realitySettings":{"serverName":"icloud.com","publicKey":"REbCbLiQwWzmUHZgBc-oCO0CMtwgvWURtWkFjNfcQkk","shortId":"4149657667076e2b","fingerprint":"edge"}}}],"remarks":"🇱🇻 Латвия"}]`
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	e := entries[0]
	if e.Type != "VLESS" {
		t.Fatalf("expected VLESS, got %s", e.Type)
	}
	if e.IP != "api.flowwow.app" || e.Port != 23356 {
		t.Fatalf("unexpected endpoint: %s:%d", e.IP, e.Port)
	}
	if !strings.Contains(e.Name, "Латвия") {
		t.Fatalf("unexpected name: %s", e.Name)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(e.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["security"] != "reality" {
		t.Fatalf("security: %v", extra["security"])
	}
	if extra["network"] != "grpc" {
		t.Fatalf("network: %v", extra["network"])
	}
	if extra["grpc-service-name"] != "api" {
		t.Fatalf("grpc-service-name: %v", extra["grpc-service-name"])
	}
	if extra["serviceName"] != "api" {
		t.Fatalf("serviceName: %v", extra["serviceName"])
	}
	if extra["pbk"] != "REbCbLiQwWzmUHZgBc-oCO0CMtwgvWURtWkFjNfcQkk" {
		t.Fatalf("pbk: %v", extra["pbk"])
	}
}

func TestParseSubscriptionBodyBase64Fallback(t *testing.T) {
	raw := "vless://10f2edcd-9ce8-4e0f-b7f3-f0d580416e7f@example.com:443?type=grpc&security=reality&pbk=abc123&sid=1#Node"
	body := base64.StdEncoding.EncodeToString([]byte(raw))
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	if entries[0].Type != "VLESS" {
		t.Fatalf("expected VLESS, got %s", entries[0].Type)
	}
}

func TestVLESSURIGrpcServiceNameBuildsOutboundTransport(t *testing.T) {
	raw := "vless://10f2edcd-9ce8-4e0f-b7f3-f0d580416e7f@example.com:443?type=grpc&security=tls&serviceName=api#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["grpc-service-name"] != "api" {
		t.Fatalf("grpc-service-name: %v", extra["grpc-service-name"])
	}
	if extra["serviceName"] != "api" {
		t.Fatalf("serviceName: %v", extra["serviceName"])
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:    entry.IP,
		Port:  entry.Port,
		Type:  entry.Type,
		Extra: entry.Extra,
	})
	if out.Transport == nil {
		t.Fatal("transport is nil")
	}
	if out.Transport.Type != "grpc" {
		t.Fatalf("transport type: %s", out.Transport.Type)
	}
	if want := wantGRPCServiceName("api"); out.Transport.ServiceName != want {
		t.Fatalf("transport service_name: %v, want %v", out.Transport.ServiceName, want)
	}
}

func TestTrojanURIWithRealityBuildsOutbound(t *testing.T) {
	raw := "trojan://secret@one.meowmeowcat.top:7443?type=tcp&headerType=none&security=reality&sni=google.com&fp=chrome&pbk=-lCQjfUSO29QFSrFrbIyHPfaSQzjIWRg7lMhaPStUzA&sid=f2b30c6723854005&spx=%2F#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "TROJAN" {
		t.Fatalf("expected TROJAN, got %s", entry.Type)
	}

	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["security"] != "reality" {
		t.Fatalf("security: %v", extra["security"])
	}
	if extra["pbk"] != "-lCQjfUSO29QFSrFrbIyHPfaSQzjIWRg7lMhaPStUzA" {
		t.Fatalf("pbk: %v", extra["pbk"])
	}
	if extra["sid"] != "f2b30c6723854005" {
		t.Fatalf("sid: %v", extra["sid"])
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})

	if out.TLS == nil {
		t.Fatalf("tls is nil")
	}
	if out.TLS.Reality == nil {
		t.Fatalf("tls.reality is nil")
	}
	if !out.TLS.Reality.Enabled {
		t.Fatalf("reality is not enabled")
	}
	if out.TLS.Reality.PublicKey != "-lCQjfUSO29QFSrFrbIyHPfaSQzjIWRg7lMhaPStUzA" {
		t.Fatalf("public_key: %v", out.TLS.Reality.PublicKey)
	}
	if out.TLS.Reality.ShortID != "f2b30c6723854005" {
		t.Fatalf("short_id: %v", out.TLS.Reality.ShortID)
	}
	rawOutbound, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal outbound: %v", err)
	}
	if strings.Contains(string(rawOutbound), `"spider_x"`) {
		t.Fatalf("unexpected reality spider_x in sing-box outbound: %s", string(rawOutbound))
	}
	if len(out.TLS.ALPN) > 0 {
		t.Fatalf("expected empty ALPN for Reality, got: %v", out.TLS.ALPN)
	}
}

// TestTrojanURIEmbeddedExtraCarriesXHTTPAndPadding: parseTrojanURI used to
// build extra as a plain literal and never read ?extra={...} at all, so a
// trojan link with xhttp/padding knobs in the embedded blob lost them
// entirely — the same defect class 1.1 fixes for vless, just never wired up
// for trojan in the first place.
func TestTrojanURIEmbeddedExtraCarriesXHTTPAndPadding(t *testing.T) {
	q := url.Values{}
	q.Set("type", "xhttp")
	q.Set("security", "tls")
	q.Set("extra", `{"path":"/api","x_padding_bytes":"200-800"}`)
	line := "trojan://secret@example.com:443?" + q.Encode() + "#Node"

	entry, err := ParseProxyURI(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["path"] != "/api" {
		t.Fatalf("path: %v", extra["path"])
	}
	if extra["x_padding_bytes"] != "200-800" {
		t.Fatalf("x_padding_bytes: %v", extra["x_padding_bytes"])
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})
	if out.Transport == nil || out.Transport.Type != "xhttp" {
		t.Fatalf("transport: %+v", out.Transport)
	}
	if out.Transport.Path != "/api" {
		t.Fatalf("transport path: %q", out.Transport.Path)
	}
	if out.Transport.XPaddingBytes != "200-800" {
		t.Fatalf("transport x_padding_bytes: %q", out.Transport.XPaddingBytes)
	}
}

// TestTrojanURIWithoutExtraStillParses is the regression guard for 1.2: a
// trojan link with no ?extra= at all must still build exactly as before.
func TestTrojanURIWithoutExtraStillParses(t *testing.T) {
	raw := "trojan://secret@example.com:443?type=tcp&sni=edge.example.com&allowInsecure=0#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})
	if out.Transport != nil {
		t.Fatalf("expected nil transport for tcp, got %+v", out.Transport)
	}
	if out.TLS == nil || out.TLS.ServerName != "edge.example.com" || out.TLS.Insecure {
		t.Fatalf("tls: %+v", out.TLS)
	}
}

// TestTrojanURIMKCPFromQuery is 1.3: trojan reaches applyTLSAndTransport the
// same way vless does, so the mKCP query knobs vless already carries through
// (task 8b) must round-trip for trojan too.
func TestTrojanURIMKCPFromQuery(t *testing.T) {
	raw := "trojan://secret@example.com:443?type=kcp&seed=secret-seed&headerType=srtp&mtu=1350#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})
	if out.Transport == nil || out.Transport.Type != "mkcp" {
		t.Fatalf("transport: %+v", out.Transport)
	}
	if out.Transport.Seed != "secret-seed" || out.Transport.HeaderType != "srtp" || out.Transport.MTU != 1350 {
		t.Fatalf("mkcp knobs lost: %+v", out.Transport)
	}
}

func TestTrojanURIGrpcAndTLSAliasesBuildsOutbound(t *testing.T) {
	raw := "trojan://secret@example.com:443?type=grpc&serviceName=api&authority=grpc.example.com&peer=edge.example.com&allowInsecure=1#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "TROJAN" {
		t.Fatalf("expected TROJAN, got %s", entry.Type)
	}

	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["network"] != "grpc" {
		t.Fatalf("network: %v", extra["network"])
	}
	if extra["grpc-service-name"] != "api" {
		t.Fatalf("grpc-service-name: %v", extra["grpc-service-name"])
	}
	if extra["serviceName"] != "api" {
		t.Fatalf("serviceName: %v", extra["serviceName"])
	}
	if extra["authority"] != "grpc.example.com" {
		t.Fatalf("authority: %v", extra["authority"])
	}
	if extra["sni"] != "edge.example.com" {
		t.Fatalf("sni: %v", extra["sni"])
	}
	insecure, ok := extra["insecure"].(bool)
	if !ok || !insecure {
		t.Fatalf("insecure: %v", extra["insecure"])
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})
	if out.Transport == nil || out.Transport.Type != "grpc" {
		t.Fatalf("transport: %+v", out.Transport)
	}
	if want := wantGRPCServiceName("api"); out.Transport.ServiceName != want {
		t.Fatalf("service_name: %v, want %v", out.Transport.ServiceName, want)
	}
	if out.Transport.Authority != "" {
		t.Fatalf("authority must be empty in sing-box grpc transport, got %q", out.Transport.Authority)
	}
	if out.TLS == nil || out.TLS.ServerName != "edge.example.com" || !out.TLS.Insecure {
		t.Fatalf("tls: %+v", out.TLS)
	}
}

func TestTrojanURINetworkGrpcParamBuildsOutbound(t *testing.T) {
	raw := "trojan://secret@example.com:443?network=grpc&grpc-service-name=api&authority=grpc.example.com&peer=edge.example.com&allowInsecure=1#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "TROJAN" {
		t.Fatalf("expected TROJAN, got %s", entry.Type)
	}

	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["network"] != "grpc" {
		t.Fatalf("network: %v", extra["network"])
	}
	if extra["grpc-service-name"] != "api" {
		t.Fatalf("grpc-service-name: %v", extra["grpc-service-name"])
	}
	if extra["serviceName"] != "api" {
		t.Fatalf("serviceName: %v", extra["serviceName"])
	}
	if extra["authority"] != "grpc.example.com" {
		t.Fatalf("authority: %v", extra["authority"])
	}
	if extra["sni"] != "edge.example.com" {
		t.Fatalf("sni: %v", extra["sni"])
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})
	if out.Transport == nil || out.Transport.Type != "grpc" {
		t.Fatalf("transport: %+v", out.Transport)
	}
	if want := wantGRPCServiceName("api"); out.Transport.ServiceName != want {
		t.Fatalf("service_name: %v, want %v", out.Transport.ServiceName, want)
	}
	if out.Transport.Authority != "" {
		t.Fatalf("authority must be empty in sing-box grpc transport, got %q", out.Transport.Authority)
	}
	if out.TLS == nil || out.TLS.ServerName != "edge.example.com" || !out.TLS.Insecure {
		t.Fatalf("tls: %+v", out.TLS)
	}
}

func TestTrojanURITcpUsesPeerAsSNIFallback(t *testing.T) {
	raw := "trojan://secret@example.com:443?peer=apple.com&allowInsecure=1#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "TROJAN" {
		t.Fatalf("expected TROJAN, got %s", entry.Type)
	}

	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["network"] != "tcp" {
		t.Fatalf("network: %v", extra["network"])
	}
	if sni, ok := extra["sni"].(string); !ok || sni != "apple.com" {
		t.Fatalf("expected peer fallback as sni for tcp, got %v", extra["sni"])
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})
	if out.Transport != nil {
		t.Fatalf("expected nil transport for tcp, got %+v", out.Transport)
	}
	if out.TLS == nil || out.TLS.ServerName != "apple.com" || !out.TLS.Insecure {
		t.Fatalf("tls: %+v", out.TLS)
	}
}

func TestTrojanURIUsesServerNameAlias(t *testing.T) {
	raw := "trojan://secret@example.com:443?type=tcp&server_name=edge.example.com&peer=apple.com&allowInsecure=1#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})
	if out.Transport != nil {
		t.Fatalf("expected nil transport for tcp, got %+v", out.Transport)
	}
	if out.TLS == nil || out.TLS.ServerName != "edge.example.com" || !out.TLS.Insecure {
		t.Fatalf("tls: %+v", out.TLS)
	}
}

func TestTrojanURITcpPreservesExplicitSni(t *testing.T) {
	// When the user explicitly sets sni= in the URI, it must be honoured
	// regardless of the insecure flag. The old code incorrectly overrode
	// it with the server IP for non-insecure TCP connections.
	raw := "trojan://secret@example.com:443?type=tcp&sni=edge.example.com&allowInsecure=0#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})

	if out.Transport != nil {
		t.Fatalf("expected nil transport for tcp, got %+v", out.Transport)
	}
	if out.TLS == nil {
		t.Fatalf("tls is nil")
	}
	// Explicit sni= must be preserved, not silently replaced with the server IP.
	if out.TLS.ServerName != "edge.example.com" {
		t.Fatalf("tls server_name: want %q got %q", "edge.example.com", out.TLS.ServerName)
	}
	if out.TLS.Insecure {
		t.Fatalf("expected insecure=false, got true")
	}
}

func TestTrojanURIUsesHostAsSNIWhenSNIAbsent(t *testing.T) {
	raw := "trojan://secret@example.com:443?type=tcp&host=edge.example.com&allowInsecure=1#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	out := buildProxyOutbound(ProxyConfig{
		IP:       entry.IP,
		Port:     entry.Port,
		Type:     entry.Type,
		Password: entry.Password,
		Extra:    entry.Extra,
	})
	if out.Transport != nil {
		t.Fatalf("expected nil transport for tcp, got %+v", out.Transport)
	}
	if out.TLS == nil || out.TLS.ServerName != "edge.example.com" || !out.TLS.Insecure {
		t.Fatalf("tls: %+v", out.TLS)
	}
}

func TestParseHysteria2URI(t *testing.T) {
	raw := "hy2://00f1a4734fd945648b7e621725695fa8@45.145.56.185:443/?obfs=salamander&obfs-password=UrIoouVH0TA8LbvphmPrxGjO5L3BnImV&sni=h2gr3.impio.space&insecure=0#impVPN%20%7C%20%D0%93%D0%B5%D1%80%D0%BC%D0%B0%D0%BD%D0%B8%D1%8F%20%F0%9F%87%A9%F0%9F%87%AA"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "HYSTERIA2" {
		t.Fatalf("expected HYSTERIA2, got %s", entry.Type)
	}
	if entry.IP != "45.145.56.185" || entry.Port != 443 {
		t.Fatalf("unexpected endpoint: %s:%d", entry.IP, entry.Port)
	}
	if entry.Name != "impVPN | Германия 🇩🇪" {
		t.Fatalf("unexpected name: %s", entry.Name)
	}

	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["password"] != "00f1a4734fd945648b7e621725695fa8" {
		t.Fatalf("password: %v", extra["password"])
	}
	if extra["sni"] != "h2gr3.impio.space" {
		t.Fatalf("sni: %v", extra["sni"])
	}
	if extra["obfs_type"] != "salamander" {
		t.Fatalf("obfs_type: %v", extra["obfs_type"])
	}
	if extra["obfs_password"] != "UrIoouVH0TA8LbvphmPrxGjO5L3BnImV" {
		t.Fatalf("obfs_password: %v", extra["obfs_password"])
	}
	insecure, ok := extra["insecure"].(bool)
	if !ok || insecure {
		t.Fatalf("insecure: %v", extra["insecure"])
	}
}

func TestParseHysteria2URIAlias(t *testing.T) {
	raw := "hysteria2://00f1a4734fd945648b7e621725695fa8@45.145.56.185:443/?obfs=salamander&obfs-password=UrIoouVH0TA8LbvphmPrxGjO5L3BnImV&sni=h2gr3.impio.space&insecure=1#Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "HYSTERIA2" {
		t.Fatalf("expected HYSTERIA2, got %s", entry.Type)
	}
	if entry.IP != "45.145.56.185" || entry.Port != 443 {
		t.Fatalf("unexpected endpoint: %s:%d", entry.IP, entry.Port)
	}

	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["password"] != "00f1a4734fd945648b7e621725695fa8" {
		t.Fatalf("password: %v", extra["password"])
	}
	insecure, ok := extra["insecure"].(bool)
	if !ok || !insecure {
		t.Fatalf("insecure: %v", extra["insecure"])
	}
}

func TestParseSubscriptionBodyUnsupported(t *testing.T) {
	_, err := ParseSubscriptionBody("not-a-subscription")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "unsupported subscription format") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFinalizeSubscriptionEntries_placeholderHost(t *testing.T) {
	in := []config.ProxyEntry{
		{ID: "1", Name: "Когда не глушат", Type: "HYSTERIA2", IP: "0.0.0.0", Port: 443, Password: "x", Extra: json.RawMessage(`{"password":"x"}`)},
		{ID: "2", Name: "Austria", Type: "HYSTERIA2", IP: "1.2.3.4", Port: 443, Password: "y"},
	}
	out := FinalizeSubscriptionEntries(in)
	if len(out) != 2 {
		t.Fatalf("len=%d", len(out))
	}
	if out[0].Type != "SECTION" || out[0].IP != "" || out[0].Port != 0 || out[0].Password != "" || len(out[0].Extra) != 0 {
		t.Fatalf("first entry: %+v", out[0])
	}
	if out[0].Name != "Когда не глушат" || out[0].ID != "1" {
		t.Fatalf("first metadata: %+v", out[0])
	}
	if out[1].Type != "HYSTERIA2" || out[1].IP != "1.2.3.4" {
		t.Fatalf("second entry: %+v", out[1])
	}
}

func TestFinalizeSubscriptionEntries_ipv6Unspecified(t *testing.T) {
	in := []config.ProxyEntry{
		{ID: "a", Name: "H", Type: "VLESS", IP: "::", Port: 443},
	}
	out := FinalizeSubscriptionEntries(in)
	if out[0].Type != "SECTION" || out[0].IP != "" {
		t.Fatalf("got %+v", out[0])
	}
}

func TestParseWireGuardURI(t *testing.T) {
	raw := "wg://privKey:pskKey@1.2.3.4:51820?public_key=pubKey&address=10.0.0.2/32,fd00::2/128&allowed_ips=0.0.0.0/0,::/0&mtu=1360#WG%20Node"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "WIREGUARD" {
		t.Fatalf("expected WIREGUARD, got %s", entry.Type)
	}
	if entry.IP != "1.2.3.4" || entry.Port != 51820 {
		t.Fatalf("unexpected endpoint: %s:%d", entry.IP, entry.Port)
	}
	var extra map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &extra); err != nil {
		t.Fatalf("extra json: %v", err)
	}
	if extra["private_key"] != "privKey" || extra["public_key"] != "pubKey" {
		t.Fatalf("unexpected keys: %+v", extra)
	}
	if extra["pre_shared_key"] != "pskKey" {
		t.Fatalf("unexpected psk: %v", extra["pre_shared_key"])
	}
}

func TestParseNaivePlusHTTPSURI(t *testing.T) {
	raw := "naive+https://myuser:mypass@naive.example:8443?sni=naive.example#MyNaive"
	entry, err := ParseProxyURI(raw)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Type != "NAIVEPROXY" || entry.IP != "naive.example" || entry.Port != 8443 {
		t.Fatalf("entry: %+v", entry)
	}
	if entry.Username != "myuser" || entry.Password != "mypass" {
		t.Fatalf("auth: %q / %q", entry.Username, entry.Password)
	}
	if entry.Name != "MyNaive" {
		t.Fatalf("name: %q", entry.Name)
	}
	var ex map[string]interface{}
	if err := json.Unmarshal(entry.Extra, &ex); err != nil {
		t.Fatal(err)
	}
	if ex["sni"] != "naive.example" {
		t.Fatalf("sni: %v", ex["sni"])
	}
}

func TestParseNaiveClientJSONSubscription(t *testing.T) {
	body := `{
  "listen": "socks://127.0.0.1:1080",
  "proxy": "https://u1:p1@us01.example.online:443",
  "log": ""
}`
	entries, err := ParseSubscriptionBody(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("len=%d", len(entries))
	}
	e := entries[0]
	if e.Type != "NAIVEPROXY" || e.IP != "us01.example.online" || e.Port != 443 {
		t.Fatalf("entry: %+v", e)
	}
	if e.Username != "u1" || e.Password != "p1" {
		t.Fatalf("auth")
	}
	var ex map[string]interface{}
	if err := json.Unmarshal(e.Extra, &ex); err != nil {
		t.Fatal(err)
	}
	if ex["naive_listen"] != "socks://127.0.0.1:1080" {
		t.Fatalf("naive_listen: %v", ex["naive_listen"])
	}
}
