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
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"resultproxy-wails/internal/config"
)

// getQueryParamCI looks up a URL query parameter case-insensitively.
// It tries the exact key first, then Title case, then UPPER CASE.
// This is needed for AWG URIs where providers use Jc/JC/jc interchangeably.
func getQueryParamCI(params url.Values, key string) string {
	if v := params.Get(key); v != "" {
		return v
	}
	// Title case: jc → Jc, jmin → Jmin
	if len(key) > 0 {
		titled := strings.ToUpper(key[:1]) + key[1:]
		if v := params.Get(titled); v != "" {
			return v
		}
	}
	// ALL CAPS: jc → JC
	if v := params.Get(strings.ToUpper(key)); v != "" {
		return v
	}
	// Brute-force: iterate all keys for case-insensitive match
	lowerKey := strings.ToLower(key)
	for k, vals := range params {
		if strings.ToLower(k) == lowerKey && len(vals) > 0 && vals[0] != "" {
			return vals[0]
		}
	}
	return ""
}



func ParseProxyURI(line string) (config.ProxyEntry, error) {
	line = strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(line, "vless://"):
		return parseVLESSURI(line)
	case strings.HasPrefix(line, "vmess://"):
		return parseVMessURI(line)
	case strings.HasPrefix(line, "ss://"):
		return parseShadowsocksURI(line)
	case strings.HasPrefix(line, "trojan://"):
		return parseTrojanURI(line)
	case strings.HasPrefix(line, "hy2://"):
		return parseHysteria2URI(line)
	case strings.HasPrefix(line, "hysteria2://"):
		return parseHysteria2URI(line)
	case strings.HasPrefix(line, "wg://"):
		return parseWireGuardURI(line)
	case strings.HasPrefix(line, "awg://"):
		return parseAmneziaWGURI(line)
	case strings.HasPrefix(line, "naive+https://"):
		return parseNaiveURI(line)
	case strings.HasPrefix(line, "naive://"):
		return parseNaiveURI(line)
	default:
		return config.ProxyEntry{}, fmt.Errorf("unsupported URI scheme: %s", truncate(line, 30))
	}
}


func ParseSubscriptionBody(body string) ([]config.ProxyEntry, error) {
	decrypted, err := tryDecryptSubscription(body)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt subscription: %w", err)
	}
	body = normalizeSubscriptionBody(decrypted)
	if body == "" {
		return nil, fmt.Errorf("subscription is empty")
	}

	if entries, ok := parseSubscriptionJSON(body); ok {
		if len(entries) == 0 {
			return nil, fmt.Errorf("no valid proxy URIs found in subscription")
		}
		return entries, nil
	}

	if entries := parseSubscriptionLines(body); len(entries) > 0 {
		return entries, nil
	}

	decoded, err := base64Decode(body)
	if err == nil {
		decoded = normalizeSubscriptionBody(decoded)
		if entries, ok := parseSubscriptionJSON(decoded); ok {
			if len(entries) == 0 {
				return nil, fmt.Errorf("no valid proxy URIs found in subscription")
			}
			return entries, nil
		}
		if entries := parseSubscriptionLines(decoded); len(entries) > 0 {
			return entries, nil
		}
	}

	return nil, fmt.Errorf("unsupported subscription format")
}

func normalizeSubscriptionBody(body string) string {
	body = strings.TrimSpace(body)
	body = strings.TrimPrefix(body, "\uFEFF")
	return strings.TrimSpace(body)
}

func parseSubscriptionLines(body string) []config.ProxyEntry {
	lines := strings.Split(body, "\n")
	var entries []config.ProxyEntry
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		entry, err := ParseProxyURI(line)
		if err != nil {
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

func parseSubscriptionJSON(body string) ([]config.ProxyEntry, bool) {
	if !strings.HasPrefix(body, "{") && !strings.HasPrefix(body, "[") {
		return nil, false
	}
	var root interface{}
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		return nil, false
	}
	var objects []map[string]interface{}
	switch v := root.(type) {
	case []interface{}:
		for _, item := range v {
			if m, ok := asMap(item); ok {
				objects = append(objects, m)
			}
		}
	case map[string]interface{}:
		objects = append(objects, v)
		if arr, ok := asSlice(v["configs"]); ok {
			for _, item := range arr {
				if m, ok := asMap(item); ok {
					objects = append(objects, m)
				}
			}
		}
	}
	if len(objects) == 0 {
		return []config.ProxyEntry{}, true
	}
	var entries []config.ProxyEntry
	for _, obj := range objects {
		parsed := parseJSONSubscriptionEntry(obj)
		if len(parsed) > 0 {
			entries = append(entries, parsed...)
		}
	}
	return entries, true
}

func parseJSONSubscriptionEntry(obj map[string]interface{}) []config.ProxyEntry {
	var entries []config.ProxyEntry

	if naiveEntries, ok := tryParseNaiveClientConfigMap(obj); ok {
		return naiveEntries
	}

	// Иногда obj сам является outbound'ом
	protocol := asString(obj["protocol"])
	if protocol == "" {
		// sing-box-style outbound uses "type" instead of "protocol".
		protocol = asString(obj["type"])
	}
	if protocol != "" {
		if entry, ok := parseJSONOutbound(obj, asString(obj["tag"])); ok {
			entries = append(entries, entry)
		}
	}

	// Иногда obj содержит массив outbounds
	outbounds, ok := asSlice(obj["outbounds"])
	if ok {
		remarks := asString(obj["remarks"]) // Top-level remarks
		groupName, selectors, isBalancer := parseBalancerGroup(obj)
		balancerEntries := collectJSONOutbounds(outbounds, remarks, groupName, selectors, isBalancer)
		if isBalancer && len(balancerEntries) == 0 {
			// The declared balancer's selector/fallbackTag prefix-matched
			// none of this config's own outbound tags — a vestigial
			// routing.balancers block whose selector uses a different tag
			// namespace than its outbounds. Dropping every outbound here
			// would silently lose every real server in the config; fall
			// back to treating it as an ordinary server list instead.
			balancerEntries = collectJSONOutbounds(outbounds, remarks, "", nil, false)
		}
		entries = append(entries, balancerEntries...)
	}

	return entries
}

// collectJSONOutbounds parses a config's outbounds into entries. When
// isBalancer is true, only outbounds whose tag prefix-matches selectors are
// kept, and each is stamped with AutoGroup=groupName.
func collectJSONOutbounds(outbounds []interface{}, remarks, groupName string, selectors []string, isBalancer bool) []config.ProxyEntry {
	var entries []config.ProxyEntry
	for _, ob := range outbounds {
		obMap, ok := asMap(ob)
		if !ok {
			continue
		}
		// In a balancer config only the selected outbounds are the pool;
		// anything else in the file is plumbing, not a server the user
		// may pick.
		if isBalancer && !tagMatchesSelector(asString(obMap["tag"]), selectors) {
			continue
		}
		name := remarks
		if name == "" {
			name = asString(obMap["tag"]) // Или используем tag как имя
		}
		entry, ok := parseJSONOutbound(obMap, name)
		if !ok {
			continue
		}
		if isBalancer {
			entry.AutoGroup = groupName
		}
		entries = append(entries, entry)
	}
	return entries
}

func parseJSONOutbound(outbound map[string]interface{}, name string) (config.ProxyEntry, bool) {
	protocol := strings.ToLower(asString(outbound["protocol"]))
	if protocol == "" {
		// Fallback for sing-box-style JSON which uses "type" instead of "protocol".
		protocol = strings.ToLower(asString(outbound["type"]))
	}
	if protocol == "freedom" || protocol == "blackhole" || protocol == "dns" {
		return config.ProxyEntry{}, false
	}

	outbound = normalizeSingBoxOutbound(protocol, outbound)
	settings, _ := asMap(outbound["settings"])
	stream, _ := asMap(outbound["streamSettings"])

	switch protocol {
	case "vless", "vmess":
		// Compact Xray VLESS puts the server and user in settings itself.
		// An explicit vnext always uses the original nested representation.
		node, user := settings, settings
		if raw, nested := settings["vnext"]; nested {
			vnext, ok := asSlice(raw)
			if !ok || len(vnext) == 0 {
				return config.ProxyEntry{}, false
			}
			node, ok = asMap(vnext[0])
			if !ok {
				return config.ProxyEntry{}, false
			}
			user = nil
			if users, _ := asSlice(node["users"]); len(users) > 0 {
				user, _ = asMap(users[0])
			}
		} else {
			addr, _ := settings["address"].(string)
			id, _ := settings["id"].(string)
			if protocol != "vless" || strings.TrimSpace(addr) == "" || strings.TrimSpace(id) == "" {
				return config.ProxyEntry{}, false
			}
			if _, err := strconv.ParseUint(asString(settings["port"]), 10, 16); err != nil {
				return config.ProxyEntry{}, false
			}
		}
		host := asString(node["address"])
		port := asInt(node["port"])
		if name == "" {
			name = strings.ToUpper(protocol)
		}
		extra := map[string]interface{}{}
		if id := asString(user["id"]); id != "" {
			extra["uuid"] = id
		}
		if protocol == "vmess" {
			if aid, ok := user["alterId"]; ok {
				extra["alterId"] = aid
			}
			if cipher := asString(user["security"]); cipher != "" {
				extra["scy"] = cipher
			}
		}
		if flow := asString(user["flow"]); flow != "" {
			extra["flow"] = flow
		}
		if enc := asString(user["encryption"]); enc != "" {
			extra["encryption"] = enc
		}
		applyOutboundRootExtras(outbound, extra)
		applyXrayStreamSettings(stream, extra)
		extraJSON, _ := json.Marshal(extra)
		return config.ProxyEntry{
			IP:      host,
			Port:    port,
			Type:    strings.ToUpper(protocol),
			Name:    name,
			Country: countryFromNameAndHost(name, host),
			Extra:   extraJSON,
		}, host != "" && port > 0
	case "trojan":
		servers, ok := asSlice(settings["servers"])
		if !ok || len(servers) == 0 {
			return config.ProxyEntry{}, false
		}
		server, ok := asMap(servers[0])
		if !ok {
			return config.ProxyEntry{}, false
		}
		host := asString(server["address"])
		port := asInt(server["port"])
		password := asString(server["password"])
		if name == "" {
			name = "TROJAN"
		}
		extra := map[string]interface{}{}
		applyOutboundRootExtras(outbound, extra)
		applyXrayStreamSettings(stream, extra)
		extraJSON, _ := json.Marshal(extra)
		return config.ProxyEntry{
			IP:       host,
			Port:     port,
			Type:     "TROJAN",
			Name:     name,
			Password: password,
			Country:  countryFromNameAndHost(name, host),
			Extra:    extraJSON,
		}, host != "" && port > 0
	case "shadowsocks", "ss":
		servers, ok := asSlice(settings["servers"])
		if !ok || len(servers) == 0 {
			return config.ProxyEntry{}, false
		}
		server, ok := asMap(servers[0])
		if !ok {
			return config.ProxyEntry{}, false
		}
		host := asString(server["address"])
		port := asInt(server["port"])
		password := asString(server["password"])
		method := asString(server["method"])
		if name == "" {
			name = "Shadowsocks"
		}
		extra := map[string]interface{}{}
		if method != "" {
			extra["method"] = method
		}
		if plugin := firstNonEmpty(asString(server["plugin"]), asString(outbound["plugin"])); plugin != "" {
			extra["plugin"] = plugin
		}
		if pluginOpts := firstNonEmpty(asString(server["plugin_opts"]), asString(outbound["plugin_opts"])); pluginOpts != "" {
			if cleaned := sanitizePluginOptsSegments(pluginOpts); cleaned != "" {
				extra["plugin_opts"] = cleaned
			}
		}
		applyOutboundRootExtras(outbound, extra)
		extraJSON, _ := json.Marshal(extra)
		return config.ProxyEntry{
			IP:       host,
			Port:     port,
			Type:     "SS",
			Name:     name,
			Password: password,
			Country:  countryFromNameAndHost(name, host),
			Extra:    extraJSON,
		}, host != "" && port > 0
	case "hysteria", "hysteria2", "hy2":
		return parseJSONHysteria2Outbound(outbound, settings, stream, name)
	case "wireguard", "amneziawg":
		return parseJSONWireGuardOutbound(outbound, settings, name, protocol)
	case "naive":
		host := asString(outbound["server"])
		port := asInt(outbound["server_port"])
		if host == "" {
			return config.ProxyEntry{}, false
		}
		if port == 0 {
			port = 443
		}
		username := asString(outbound["username"])
		password := asString(outbound["password"])
		if name == "" {
			name = "Naive"
		}
		extra := map[string]interface{}{}
		if tls, ok := asMap(outbound["tls"]); ok {
			if sn := asString(tls["server_name"]); sn != "" {
				extra["sni"] = sn
			}
			if insecure, ok := tls["insecure"].(bool); ok && insecure {
				extra["insecure"] = true
			}
			if alpn, ok := asSlice(tls["alpn"]); ok && len(alpn) > 0 {
				var parts []string
				for _, a := range alpn {
					if s := asString(a); s != "" {
						parts = append(parts, s)
					}
				}
				if len(parts) > 0 {
					extra["alpn"] = strings.Join(parts, ",")
				}
			}
		}
		extraJSON, _ := json.Marshal(extra)
		return config.ProxyEntry{
			IP:       host,
			Port:     port,
			Type:     "NAIVEPROXY",
			Name:     name,
			Username: username,
			Password: password,
			Country:  countryFromNameAndHost(name, host),
			Extra:    extraJSON,
		}, username != "" && password != ""
	default:
		return config.ProxyEntry{}, false
	}
}

// applyOutboundRootExtras copies protocol-agnostic sing-box root fields
// (packet_encoding, global_padding, authenticated_length, multiplex) into extra.
func applyOutboundRootExtras(outbound map[string]interface{}, extra map[string]interface{}) {
	if pe := firstNonEmpty(asString(outbound["packet_encoding"]), asString(outbound["packetEncoding"])); pe != "" {
		extra["packet_encoding"] = pe
	}
	if b, ok := outbound["global_padding"].(bool); ok && b {
		extra["global_padding"] = true
	}
	if b, ok := outbound["authenticated_length"].(bool); ok && b {
		extra["authenticated_length"] = true
	}
	if mux, ok := asMap(outbound["multiplex"]); ok && len(mux) > 0 {
		extra["multiplex"] = mux
	}
}

// applyXrayStreamSettings copies Xray streamSettings (including normalized
// sing-box transport/tls blocks) into extra. Shared across vless, vmess and
// trojan so no protocol branch silently lags behind the others.
func applyXrayStreamSettings(stream map[string]interface{}, extra map[string]interface{}) {
	if len(stream) == 0 {
		return
	}
	if network := asString(stream["network"]); network != "" {
		extra["network"] = network
	}
	if security := asString(stream["security"]); security != "" {
		extra["security"] = security
	}
	if tls, ok := asMap(stream["tlsSettings"]); ok {
		if sni := asString(tls["serverName"]); sni != "" {
			extra["sni"] = sni
		}
		if pin := firstNonEmpty(
			asString(tls["pinnedPeerCertSha256"]),
			asString(tls["pinned_peer_cert_sha256"]),
			asString(tls["pinSHA256"]),
			asString(tls["pin_sha256"]),
		); pin != "" {
			extra["pinnedPeerCertSha256"] = pin
		}
		if pubPins, ok := tls["certificate_public_key_sha256"]; ok && pubPins != nil {
			extra["certificate_public_key_sha256"] = pubPins
		}
		if fp := asString(tls["fingerprint"]); fp != "" {
			extra["fp"] = fp
		}
		if alpnStr := joinJSONStringList(tls["alpn"]); alpnStr != "" {
			extra["alpn"] = alpnStr
		}
		if insecure := tls["allowInsecure"]; insecure != nil {
			if b, ok := insecure.(bool); ok {
				extra["insecure"] = b
			}
		}
		if v := firstNonEmpty(asString(tls["minVersion"]), asString(tls["min_version"])); v != "" {
			extra["min_version"] = v
		}
		if v := firstNonEmpty(asString(tls["maxVersion"]), asString(tls["max_version"])); v != "" {
			extra["max_version"] = v
		}
		if cs := firstNonEmpty(joinJSONStringList(tls["cipherSuites"]), joinJSONStringList(tls["cipher_suites"])); cs != "" {
			extra["cipher_suites"] = cs
		}
		if cp := firstNonEmpty(joinJSONStringList(tls["curvePreferences"]), joinJSONStringList(tls["curve_preferences"])); cp != "" {
			extra["curve_preferences"] = cp
		}
		if b, ok := tls["disable_sni"].(bool); ok && b {
			extra["disable_sni"] = true
		} else if b, ok := tls["disableSNI"].(bool); ok && b {
			extra["disable_sni"] = true
		}
		if b, ok := tls["fragment"].(bool); ok && b {
			extra["fragment"] = true
		}
		if d := firstNonEmpty(asString(tls["fragment_fallback_delay"]), asString(tls["fragmentFallbackDelay"])); d != "" {
			extra["fragment_fallback_delay"] = d
		}
		if b, ok := tls["record_fragment"].(bool); ok && b {
			extra["record_fragment"] = true
		} else if b, ok := tls["recordFragment"].(bool); ok && b {
			extra["record_fragment"] = true
		}
		if sp := asString(tls["spoof"]); sp != "" {
			extra["spoof"] = sp
		}
		if sm := firstNonEmpty(asString(tls["spoof_method"]), asString(tls["spoofMethod"])); sm != "" {
			extra["spoof_method"] = sm
		}
		if echObj, ok := asMap(tls["ech"]); ok && len(echObj) > 0 {
			extra["ech"] = echObj
		} else if echList := firstNonEmpty(asString(tls["echConfigList"]), asString(tls["ech_config_list"])); echList != "" {
			extra["ech"] = echList
		}
	}
	if grpc, ok := asMap(stream["grpcSettings"]); ok {
		if sn := firstNonEmpty(asString(grpc["serviceName"]), asString(grpc["service_name"])); sn != "" {
			extra["grpc-service-name"] = sn
			extra["serviceName"] = sn
		}
		if auth := asString(grpc["authority"]); auth != "" {
			extra["authority"] = auth
		}
		if idle := firstNonEmpty(asString(grpc["idle_timeout"]), asString(grpc["idleTimeout"])); idle != "" {
			extra["idle_timeout"] = idle
		}
		if ping := firstNonEmpty(
			asString(grpc["ping_timeout"]),
			asString(grpc["pingTimeout"]),
			asString(grpc["health_check_timeout"]),
			asString(grpc["healthCheckTimeout"]),
		); ping != "" {
			extra["ping_timeout"] = ping
		}
		if p, ok := grpc["permit_without_stream"].(bool); ok && p {
			extra["permit_without_stream"] = true
		} else if p, ok := grpc["permitWithoutStream"].(bool); ok && p {
			extra["permit_without_stream"] = true
		}
	}
	if ws, ok := asMap(stream["wsSettings"]); ok {
		if p := asString(ws["path"]); p != "" {
			extra["path"] = p
		}
		if host := asString(ws["host"]); host != "" {
			extra["host"] = host
		}
		if h, ok := asMap(ws["headers"]); ok && len(h) > 0 {
			extra["headers"] = h
			for k, v := range h {
				if strings.EqualFold(k, "host") {
					if hostHeader := asString(v); hostHeader != "" {
						extra["host"] = hostHeader
					}
					break
				}
			}
		}
		if ed := asInt(ws["max_early_data"]); ed > 0 {
			extra["max_early_data"] = ed
		}
		if edh := asString(ws["early_data_header_name"]); edh != "" {
			extra["early_data_header_name"] = edh
		}
	}
	if hu, ok := asMap(stream["httpupgradeSettings"]); ok {
		if p := asString(hu["path"]); p != "" {
			extra["path"] = p
		}
		if h := asString(hu["host"]); h != "" {
			extra["host"] = h
		}
		if hdrs, ok := asMap(hu["headers"]); ok && len(hdrs) > 0 {
			extra["headers"] = hdrs
		}
	}
	if httpCfg, ok := asMap(stream["httpSettings"]); ok {
		if p := asString(httpCfg["path"]); p != "" {
			extra["path"] = p
		}
		switch h := httpCfg["host"].(type) {
		case string:
			if strings.TrimSpace(h) != "" {
				extra["host"] = strings.TrimSpace(h)
			}
		case []interface{}:
			if len(h) > 0 {
				if s := asString(h[0]); s != "" {
					extra["host"] = s
				}
			}
		}
		if m := asString(httpCfg["method"]); m != "" {
			extra["method"] = m
		}
		if hdrs, ok := asMap(httpCfg["headers"]); ok && len(hdrs) > 0 {
			extra["headers"] = hdrs
		}
	}
	if tcpCfg, ok := asMap(stream["tcpSettings"]); ok {
		if hdr, ok := asMap(tcpCfg["header"]); ok && len(hdr) > 0 {
			extra["header"] = hdr
		}
	}
	xhttp, hasXHTTP := asMap(stream["xhttpSettings"])
	if !hasXHTTP {
		xhttp, hasXHTTP = asMap(stream["splithttpSettings"])
	}
	if hasXHTTP {
		if p := asString(xhttp["path"]); p != "" {
			extra["path"] = p
		}
		switch h := xhttp["host"].(type) {
		case string:
			if h != "" {
				extra["host"] = h
			}
		case []interface{}:
			if len(h) > 0 {
				if s := asString(h[0]); s != "" {
					extra["host"] = s
				}
			}
		}
		if mode := asString(xhttp["mode"]); mode != "" {
			extra["mode"] = mode
		}
		if method := asString(xhttp["method"]); method != "" {
			extra["method"] = method
		}
		if hdrs, ok := asMap(xhttp["headers"]); ok && len(hdrs) > 0 {
			extra["headers"] = hdrs
		}
		if dl, ok := asMap(xhttp["downloadSettings"]); ok && len(dl) > 0 {
			extra["downloadSettings"] = dl
		} else if dl, ok := asMap(xhttp["download"]); ok && len(dl) > 0 {
			extra["download"] = dl
		}
		if innerExtra, ok := asMap(xhttp["extra"]); ok {
			for k, v := range innerExtra {
				extra[k] = v
			}
		} else {
			// A nested extra replaces direct options as a unit. Only read
			// allowlisted transport keys when there is no such object.
			for _, key := range []string{
				"xPaddingBytes", "xPaddingObfsMode", "xPaddingKey", "xPaddingHeader", "xPaddingPlacement", "xPaddingMethod",
				"uplinkHTTPMethod", "uplinkDataPlacement", "uplinkDataKey", "uplinkChunkSize", "xmux",
			} {
				if value := xhttp[key]; value != nil {
					extra[key] = value
				}
			}
		}
		normalizeVLESSExtraPadding(extra)
	}
	applyKCPSettings(stream, extra)
	if reality, ok := asMap(stream["realitySettings"]); ok {
		if sni := asString(reality["serverName"]); sni != "" {
			extra["sni"] = sni
		}
		if pbk := asString(reality["publicKey"]); pbk != "" {
			extra["pbk"] = pbk
		}
		if sid := asString(reality["shortId"]); sid != "" {
			extra["sid"] = sid
		}
		if fp := asString(reality["fingerprint"]); fp != "" {
			extra["fp"] = fp
		}
		if spx := asString(reality["spiderX"]); spx != "" {
			extra["spx"] = spx
		}
	}
}

// applyKCPSettings copies Xray's streamSettings.kcpSettings into extra.
func applyKCPSettings(stream map[string]interface{}, extra map[string]interface{}) {
	kcp, ok := asMap(stream["kcpSettings"])
	if !ok {
		return
	}
	if seed := asString(kcp["seed"]); seed != "" {
		extra["seed"] = seed
	}
	// Xray nests the obfuscation header type one level deeper.
	if header, ok := asMap(kcp["header"]); ok {
		if ht := asString(header["type"]); ht != "" {
			extra["headerType"] = ht
		}
	}
	for _, k := range []string{
		"mtu", "tti", "uplinkCapacity", "downlinkCapacity",
		"readBufferSize", "writeBufferSize",
	} {
		if n := asInt(kcp[k]); n > 0 {
			extra[k] = n
		}
	}
	if congestion, ok := kcp["congestion"].(bool); ok && congestion {
		extra["congestion"] = true
	}
}

// parseJSONWireGuardOutbound handles both Xray-style ("settings" sub-object)
// and sing-box-style (fields at root) WireGuard / AmneziaWG outbounds.
// The output type is "AMNEZIAWG" if any amnezia parameter is present (or
// protocol is explicitly amneziawg), otherwise "WIREGUARD".
func parseJSONWireGuardOutbound(outbound, settings map[string]interface{}, name, protocol string) (config.ProxyEntry, bool) {
	pick := func(key, altKey string) interface{} {
		if v, ok := outbound[key]; ok && v != nil {
			return v
		}
		if altKey != "" {
			if v, ok := outbound[altKey]; ok && v != nil {
				return v
			}
		}
		if settings != nil {
			if v, ok := settings[key]; ok && v != nil {
				return v
			}
			if altKey != "" {
				if v, ok := settings[altKey]; ok && v != nil {
					return v
				}
			}
		}
		return nil
	}

	stringList := func(v interface{}) []string {
		switch t := v.(type) {
		case []interface{}:
			var out []string
			for _, it := range t {
				if s := asString(it); s != "" {
					out = append(out, s)
				}
			}
			return out
		case string:
			return splitCSV(t)
		default:
			return nil
		}
	}

	privateKey := asString(pick("private_key", "secretKey"))
	publicKey := asString(pick("public_key", "publicKey"))
	preSharedKey := asString(pick("pre_shared_key", "preSharedKey"))
	address := stringList(pick("address", "localAddresses"))
	allowedIPs := stringList(pick("allowed_ips", "allowedIPs"))
	mtu := asInt(pick("mtu", "MTU"))

	// Server endpoint may live at the outbound root (sing-box) or inside
	// settings.peers[0] (Xray uses peer.endpoint = "host:port"). Do NOT
	// fall back to the "address" field here — in WireGuard configs that's
	// the local interface address, not the server.
	host := asString(pick("server", ""))
	port := asInt(pick("server_port", ""))

	if peers, ok := asSlice(pick("peers", "")); ok && len(peers) > 0 {
		if peer, ok := asMap(peers[0]); ok {
			if publicKey == "" {
				publicKey = asString(peer["public_key"])
				if publicKey == "" {
					publicKey = asString(peer["publicKey"])
				}
			}
			if preSharedKey == "" {
				preSharedKey = asString(peer["pre_shared_key"])
				if preSharedKey == "" {
					preSharedKey = asString(peer["preSharedKey"])
				}
			}
			if len(allowedIPs) == 0 {
				allowedIPs = stringList(peer["allowed_ips"])
				if len(allowedIPs) == 0 {
					allowedIPs = stringList(peer["allowedIPs"])
				}
			}
			if host == "" {
				host = asString(peer["address"])
				if host == "" {
					host = asString(peer["server"])
				}
			}
			if port == 0 {
				port = asInt(peer["port"])
				if port == 0 {
					port = asInt(peer["server_port"])
				}
			}
			// Xray peer.endpoint = "host:port".
			if (host == "" || port == 0) {
				if ep := asString(peer["endpoint"]); ep != "" {
					if i := strings.LastIndex(ep, ":"); i > 0 {
						if host == "" {
							host = ep[:i]
						}
						if port == 0 {
							port, _ = strconv.Atoi(ep[i+1:])
						}
					}
				}
			}
		}
	}

	extra := map[string]interface{}{
		"private_key": privateKey,
		"public_key":  publicKey,
	}
	if len(address) > 0 {
		extra["address"] = address
	}
	if len(allowedIPs) > 0 {
		extra["allowed_ips"] = allowedIPs
	}
	if preSharedKey != "" {
		extra["pre_shared_key"] = preSharedKey
	}
	if mtu > 0 {
		extra["mtu"] = mtu
	}

	// Amnezia obfuscation block (sing-box-extended). Field names are
	// already snake_case in JSON subscriptions; copy known keys only so we
	// don't smuggle unknown junk into the engine config.
	hasAmnezia := false
	if amRaw := pick("amnezia", ""); amRaw != nil {
		if am, ok := asMap(amRaw); ok {
			amOut := map[string]interface{}{}
			intKeys := []string{"jc", "jmin", "jmax", "s1", "s2", "s3", "s4"}
			for _, k := range intKeys {
				if v, ok := am[k]; ok && v != nil {
					amOut[k] = asInt(v)
				}
			}
			// H1-H4 may carry an AWG 2.0 "low-high" range as a string;
			// preserve strings so amneziaFromExtra can randomize at build time.
			headerKeys := []string{"h1", "h2", "h3", "h4"}
			for _, k := range headerKeys {
				if v, ok := am[k]; ok && v != nil {
					if s, isStr := v.(string); isStr {
						s = strings.TrimSpace(s)
						if s != "" {
							amOut[k] = s
						}
					} else {
						amOut[k] = asInt(v)
					}
				}
			}
			strKeys := []string{"i1", "i2", "i3", "i4", "i5"}
			for _, k := range strKeys {
				if v := asString(am[k]); v != "" {
					amOut[k] = v
				}
			}
			// AmneziaWG 3.0 device knobs. Providers spell them either
			// snake_case or in .conf style (HeaderProtectionKey), so match
			// on the normalized form.
			for _, k := range awg3Keys {
				for rawKey, rawVal := range am {
					if normalizeAWGKey(rawKey) != normalizeAWGKey(k) {
						continue
					}
					if v := asString(rawVal); v != "" {
						amOut[k] = v
					}
					break
				}
			}
			// AmneziaWG 3.1 switches. Carried as the raw string so one reader
			// (awgBoolFromAny) decides what on/off/true/1 mean, instead of each
			// parser inventing its own.
			for _, k := range awg31Keys {
				for rawKey, rawVal := range am {
					if normalizeAWGKey(rawKey) != normalizeAWGKey(k) {
						continue
					}
					if v := asString(rawVal); v != "" {
						amOut[k] = v
					}
					break
				}
			}
			if len(amOut) > 0 {
				extra["amnezia"] = amOut
				hasAmnezia = true
			}
		}
	}

	if name == "" {
		if hasAmnezia || protocol == "amneziawg" {
			name = "AmneziaWG"
		} else {
			name = "WireGuard"
		}
	}

	outType := "WIREGUARD"
	if hasAmnezia || protocol == "amneziawg" {
		outType = "AMNEZIAWG"
	}

	extraJSON, _ := json.Marshal(extra)
	return config.ProxyEntry{
		IP:      host,
		Port:    port,
		Type:    outType,
		Name:    name,
		Country: countryFromNameAndHost(name, host),
		Extra:   extraJSON,
	}, host != "" && port > 0 && privateKey != "" && publicKey != ""
}

func asMap(v interface{}) (map[string]interface{}, bool) {
	m, ok := v.(map[string]interface{})
	return m, ok
}

func asSlice(v interface{}) ([]interface{}, bool) {
	s, ok := v.([]interface{})
	return s, ok
}

func asString(v interface{}) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func asInt(v interface{}) int {
	switch t := v.(type) {
	case int:
		return t
	case int32:
		return int(t)
	case int64:
		return int(t)
	case float32:
		return int(t)
	case float64:
		return int(t)
	case json.Number:
		i, _ := t.Int64()
		return int(i)
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(t))
		return i
	default:
		return 0
	}
}

// applyDefaultIfAbsent sets extra[key] = fallback only when the key is not
// already present. Used for fields like "network"/"security" that carry a
// hard-coded default: the default must lose to a value already merged in from
// ?extra={...}, not silently overwrite it.
func applyDefaultIfAbsent(extra map[string]interface{}, key, fallback string) {
	if _, ok := extra[key]; !ok {
		extra[key] = fallback
	}
}

// applyQueryOverrides copies each entry of values into extra, but only when
// the query actually supplied a non-empty value for it. An empty/absent query
// param must not stomp a value ?extra={...} already provided — that silent
// overwrite is the defect class this whole pass exists to close.
func applyQueryOverrides(extra map[string]interface{}, values map[string]string) {
	for key, value := range values {
		if value != "" {
			extra[key] = value
		}
	}
}

// applyMKCPQueryParams copies mKCP's query-string knobs into extra. Shared
// between vless:// and trojan:// — outbound.go's "kcp"/"mkcp" transport branch
// (applyTransportOnly, reached via applyTLSAndTransport) does not look at the
// proxy type, so a trojan link needs these knobs exactly as much as a vless one.
func applyMKCPQueryParams(params url.Values, extra map[string]interface{}) {
	// mKCP knobs ride as plain query params in the URI. Only non-empty ones
	// are stored: every other transport shares this extra map.
	for _, k := range []string{
		"seed", "headerType",
		"uplinkCapacity", "downlinkCapacity",
		"readBufferSize", "writeBufferSize",
	} {
		if v := strings.TrimSpace(params.Get(k)); v != "" {
			extra[k] = v
		}
	}
	// mtu/tti/congestion must land as native int/bool: outbound.go's mkcp branch
	// reads mtu/tti through positiveIntFromExtra and congestion through
	// getBoolField, neither of which parses a quoted "true"/"-5" the way
	// intFromExtra does. mtu/tti are also core uint32 fields (option/v2ray_transport.go),
	// so a negative value here is dropped rather than stored — outbound.go's own
	// positivity filter would catch it too, but there is no reason to carry a
	// value known bad this early.
	if mtu := strings.TrimSpace(params.Get("mtu")); mtu != "" {
		if n, err := strconv.Atoi(mtu); err == nil && n > 0 {
			extra["mtu"] = n
		}
	}
	if tti := strings.TrimSpace(params.Get("tti")); tti != "" {
		if n, err := strconv.Atoi(tti); err == nil && n > 0 {
			extra["tti"] = n
		}
	}
	if congestion := strings.TrimSpace(params.Get("congestion")); congestion != "" {
		if b, ok := parseBoolFlexibleOK(congestion); ok {
			extra["congestion"] = b
		}
	}
}

// applyTLSQueryParams parses TLS verification, pinning, ECH and anti-DPI
// fragmentation/spoof parameters from VLESS/Trojan URI query strings without
// stomping values already supplied via ?extra={...}.
func applyTLSQueryParams(params url.Values, extra map[string]interface{}) {
	insecureAliases := []string{"insecure", "allowInsecure", "allow_insecure", "skip-cert-verify", "skip_cert_verify"}
	for _, key := range insecureAliases {
		if _, ok := params[key]; ok {
			extra["insecure"] = parseBoolFlexible(firstNonEmpty(
				params.Get("insecure"),
				params.Get("allowInsecure"),
				params.Get("allow_insecure"),
				params.Get("skip-cert-verify"),
				params.Get("skip_cert_verify"),
			))
			break
		}
	}
	if pin := firstNonEmpty(
		params.Get("pinnedPeerCertSha256"),
		params.Get("pinned_peer_cert_sha256"),
		params.Get("pinSHA256"),
		params.Get("pinsha256"),
		params.Get("pin_sha256"),
		params.Get("pcs"),
	); pin != "" {
		extra["pinnedPeerCertSha256"] = pin
	}
	if ech := firstNonEmpty(params.Get("ech"), params.Get("echConfigList"), params.Get("ech_config_list")); ech != "" {
		extra["ech"] = ech
	}
	if raw := firstNonEmpty(params.Get("fragment"), params.Get("tls-fragment"), params.Get("tls_fragment")); raw != "" {
		if b, ok := parseBoolFlexibleOK(raw); ok {
			extra["fragment"] = b
		}
	}
	if d := firstNonEmpty(params.Get("fragment_fallback_delay"), params.Get("fragmentFallbackDelay")); d != "" {
		extra["fragment_fallback_delay"] = d
	}
	if raw := firstNonEmpty(params.Get("record_fragment"), params.Get("recordFragment"), params.Get("record-fragment")); raw != "" {
		if b, ok := parseBoolFlexibleOK(raw); ok {
			extra["record_fragment"] = b
		}
	}
	if raw := firstNonEmpty(params.Get("disable_sni"), params.Get("disableSNI"), params.Get("disable-sni")); raw != "" {
		if b, ok := parseBoolFlexibleOK(raw); ok {
			extra["disable_sni"] = b
		}
	}
	if sp := strings.TrimSpace(params.Get("spoof")); sp != "" {
		extra["spoof"] = sp
	}
	if sm := firstNonEmpty(params.Get("spoof_method"), params.Get("spoofMethod"), params.Get("spoof-method")); sm != "" {
		extra["spoof_method"] = sm
	}
	if pe := firstNonEmpty(params.Get("packetEncoding"), params.Get("packet_encoding"), params.Get("packet-encoding")); pe != "" {
		extra["packet_encoding"] = pe
	}
}

func parseVLESSURI(uri string) (config.ProxyEntry, error) {
	u, err := url.Parse(strings.Replace(uri, "vless://", "http://", 1))
	if err != nil {
		return config.ProxyEntry{}, fmt.Errorf("parsing VLESS URI: %w", err)
	}

	port, _ := strconv.Atoi(u.Port())
	if port == 0 && u.Port() == "" {
		port = 443
	}
	name := "VLESS"
	if u.Fragment != "" {
		name, _ = url.PathUnescape(u.Fragment)
	}

	params := u.Query()

	extra := map[string]interface{}{}
	mergeURLEmbeddedExtra(extra, params.Get("extra"))

	extra["uuid"] = u.User.Username()
	// A default here must not overwrite what ?extra={...} already provided:
	// fall back to it only when neither the query nor the embedded extra
	// carries the key. This is the fix for the reality-collapses-to-none bug —
	// the old unconditional assignment ran after the embedded-extra merge and
	// beat it with the plain-TLS default every time security= was absent from
	// the query.
	if network := firstNonEmpty(params.Get("type"), params.Get("network")); network != "" {
		extra["network"] = strings.ToLower(strings.TrimSpace(network))
	} else {
		applyDefaultIfAbsent(extra, "network", "tcp")
	}
	if security := params.Get("security"); security != "" {
		extra["security"] = security
	} else {
		applyDefaultIfAbsent(extra, "security", "none")
	}
	sni := firstNonEmpty(
		params.Get("sni"),
		params.Get("serverName"),
		params.Get("servername"),
		params.Get("server_name"),
		params.Get("peer"),
	)
	fp := firstNonEmpty(
		params.Get("fp"),
		params.Get("client-fingerprint"),
		params.Get("clientFingerprint"),
		params.Get("client_fingerprint"),
	)
	// Every other query knob only overwrites the embedded-extra value when the
	// query actually carries it non-empty — an absent query param must not
	// stomp a value ?extra={...} already supplied.
	applyQueryOverrides(extra, map[string]string{
		"sni":    sni,
		"fp":     fp,
		"pbk":    params.Get("pbk"),
		"sid":    params.Get("sid"),
		"spx":    params.Get("spx"),
		"flow":   params.Get("flow"),
		"path":   params.Get("path"),
		"host":   params.Get("host"),
		"alpn":   params.Get("alpn"),
		"mode":   params.Get("mode"),
		"method": params.Get("method"),
	})
	if enc := params.Get("encryption"); enc != "" {
		extra["encryption"] = enc
	}
	applyTLSQueryParams(params, extra)
	if grpcServiceName := firstNonEmpty(
		params.Get("grpc-service-name"),
		params.Get("serviceName"),
		params.Get("service_name"),
		params.Get("grpc_service_name"),
	); grpcServiceName != "" {
		extra["grpc-service-name"] = grpcServiceName
		extra["serviceName"] = grpcServiceName
	}
	if grpcAuthority := firstNonEmpty(
		params.Get("authority"),
		params.Get("grpc-authority"),
		params.Get("grpc_authority"),
	); grpcAuthority != "" {
		extra["authority"] = grpcAuthority
	}
	applyMKCPQueryParams(params, extra)

	normalizeVLESSExtraPadding(extra)

	extraJSON, _ := json.Marshal(extra)
	host := u.Hostname()
	return config.ProxyEntry{
		IP:      host,
		Port:    port,
		Type:    "VLESS",
		Name:    name,
		Country: countryFromNameAndHost(name, host),
		Extra:   extraJSON,
	}, nil
}

func parseVMessURI(uri string) (config.ProxyEntry, error) {
	b64 := strings.TrimPrefix(uri, "vmess://")
	decoded, err := base64Decode(b64)
	if err != nil {
		return config.ProxyEntry{}, fmt.Errorf("decoding VMess: %w", err)
	}

	var v map[string]interface{}
	if err := json.Unmarshal([]byte(decoded), &v); err != nil {
		return config.ProxyEntry{}, fmt.Errorf("parsing VMess JSON: %w", err)
	}

	host, _ := v["add"].(string)
	portVal, _ := v["port"]
	port := toInt(portVal)
	name, _ := v["ps"].(string)
	if name == "" {
		name = "VMess"
	}

	extra := map[string]interface{}{
		"uuid":    v["id"],
		"alterId": v["aid"],
		"network": v["net"],
		"path":    v["path"],
		"host":    v["host"],
	}
	if tls, ok := v["tls"].(string); ok && tls == "tls" {
		extra["security"] = "tls"
		extra["tls"] = true
		if sni, ok := v["sni"].(string); ok {
			extra["sni"] = sni
		}
	}
	// In the vmess:// JSON, "type" is the mKCP header type and "path" carries the
	// mKCP seed — but only when the network is kcp. For ws/tcp those two fields mean
	// something else entirely, so the mapping must stay gated on the network.
	if net := strings.ToLower(strings.TrimSpace(stringFromExtraValue(v["net"]))); net == "kcp" || net == "mkcp" {
		if headerType := strings.TrimSpace(stringFromExtraValue(v["type"])); headerType != "" {
			extra["headerType"] = headerType
		}
		if seed := strings.TrimSpace(stringFromExtraValue(v["path"])); seed != "" {
			extra["seed"] = seed
		}
	}

	extraJSON, _ := json.Marshal(extra)
	return config.ProxyEntry{
		IP:      host,
		Port:    port,
		Type:    "VMESS",
		Name:    name,
		Country: countryFromNameAndHost(name, host),
		Extra:   extraJSON,
	}, nil
}

func parseShadowsocksURI(uri string) (config.ProxyEntry, error) {
	remainder := strings.TrimPrefix(uri, "ss://")
	name := "Shadowsocks"
	if idx := strings.Index(remainder, "#"); idx >= 0 {
		name, _ = url.PathUnescape(remainder[idx+1:])
		remainder = remainder[:idx]
	}

	// SIP002 puts the SIP003 plugin in the query string; the legacy base64 form
	// keeps it right after the blob. Split it off up front: the legacy branch fed
	// "?plugin=..." straight into base64Decode and lost the whole link, and the
	// SIP002 branch dropped the query without looking at it.
	query := ""
	if idx := strings.Index(remainder, "?"); idx >= 0 {
		query = remainder[idx+1:]
		remainder = remainder[:idx]
	}

	var method, password, host string
	var port int

	if strings.Contains(remainder, "@") {
		parts := strings.SplitN(remainder, "@", 2)
		decoded, err := base64Decode(parts[0])
		if err != nil {
			return config.ProxyEntry{}, fmt.Errorf("decoding SS auth: %w", err)
		}
		authParts := strings.SplitN(decoded, ":", 2)
		if len(authParts) == 2 {
			method = authParts[0]
			password = authParts[1]
		}
		// The query was already split off remainder above, so parts[1] cannot
		// contain a "?" at this point.
		serverPart := parts[1]
		hp := strings.SplitN(serverPart, ":", 2)
		host = hp[0]
		if len(hp) > 1 {
			port, _ = strconv.Atoi(hp[1])
		}
	} else {
		decoded, err := base64Decode(remainder)
		if err != nil {
			return config.ProxyEntry{}, fmt.Errorf("decoding SS: %w", err)
		}
		if strings.Contains(decoded, "@") {
			parts := strings.SplitN(decoded, "@", 2)
			authParts := strings.SplitN(parts[0], ":", 2)
			if len(authParts) == 2 {
				method = authParts[0]
				password = authParts[1]
			}
			hp := strings.SplitN(parts[1], ":", 2)
			host = hp[0]
			if len(hp) > 1 {
				port, _ = strconv.Atoi(hp[1])
			}
		}
	}

	if method == "" {
		method = "aes-256-gcm"
	}

	extra := map[string]interface{}{"method": method}
	if values, err := url.ParseQuery(query); err == nil {
		if raw := strings.TrimSpace(values.Get("plugin")); raw != "" {
			// pluginName (not "name" — that would shadow the display name
			// parsed above from the URI fragment).
			pluginName, opts := raw, ""
			if i := strings.Index(raw, ";"); i >= 0 {
				pluginName, opts = strings.TrimSpace(raw[:i]), strings.TrimSpace(raw[i+1:])
			}
			extra["plugin"] = pluginName
			if opts != "" {
				// ParsePluginOptions (transport/sip003) errors "empty key in ..."
				// on a stray "" segment from consecutive/leading/trailing
				// semicolons, and that error aborts outbound creation. Drop
				// empty segments before they ever reach the core.
				if opts = sanitizePluginOptsSegments(opts); opts != "" {
					extra["plugin_opts"] = opts
				}
			}
		}
	}
	extraJSON, _ := json.Marshal(extra)

	return config.ProxyEntry{
		IP:       host,
		Port:     port,
		Type:     "SS",
		Name:     name,
		Password: password,
		Country:  countryFromNameAndHost(name, host),
		Extra:    extraJSON,
	}, nil
}

// sanitizePluginOptsSegments drops empty ";"-delimited segments from a SIP003
// plugin_opts string (produced by e.g. "obfs-local;;obfs=http" or a trailing
// ";"). ParsePluginOptions (transport/sip003/args.go) treats an empty segment
// as a hard "empty key" error, which aborts outbound creation for the node.
func sanitizePluginOptsSegments(opts string) string {
	parts := strings.Split(opts, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ";")
}

func parseTrojanURI(uri string) (config.ProxyEntry, error) {
	u, err := url.Parse(strings.Replace(uri, "trojan://", "http://", 1))
	if err != nil {
		return config.ProxyEntry{}, fmt.Errorf("parsing Trojan URI: %w", err)
	}

	port, _ := strconv.Atoi(u.Port())
	if port == 0 && u.Port() == "" {
		port = 443
	}
	password := u.User.Username()
	name := "Trojan"
	if u.Fragment != "" {
		name, _ = url.PathUnescape(u.Fragment)
	}

	params := u.Query()

	extra := map[string]interface{}{}
	mergeURLEmbeddedExtra(extra, params.Get("extra"))

	// network decides which alias order the sni fallback below uses (grpc
	// prefers sni over peer, everything else prefers peer), so it must be
	// resolved before that decision — with the same "query wins over embedded,
	// embedded wins over the tcp default" priority as everything else here.
	if networkQuery := firstNonEmpty(params.Get("network"), params.Get("type")); networkQuery != "" {
		extra["network"] = strings.ToLower(strings.TrimSpace(networkQuery))
	} else {
		applyDefaultIfAbsent(extra, "network", "tcp")
	}
	network := strings.ToLower(strings.TrimSpace(stringFromExtraValue(extra["network"])))
	isGrpcNetwork := network == "grpc"

	var sni string
	if isGrpcNetwork {
		sni = firstNonEmpty(
			params.Get("sni"),
			params.Get("peer"),
			params.Get("serverName"),
			params.Get("servername"),
			params.Get("server_name"),
		)
	} else {
		sni = firstNonEmpty(
			params.Get("sni"),
			params.Get("serverName"),
			params.Get("servername"),
			params.Get("server_name"),
			params.Get("peer"),
		)
	}

	if security := params.Get("security"); security != "" {
		extra["security"] = security
	} else {
		applyDefaultIfAbsent(extra, "security", "tls")
	}

	fp := firstNonEmpty(
		params.Get("fp"),
		params.Get("client-fingerprint"),
		params.Get("clientFingerprint"),
		params.Get("client_fingerprint"),
	)
	// Every other query knob only overwrites the embedded-extra value when the
	// query actually carries it non-empty — an absent query param must not
	// stomp a value ?extra={...} already supplied.
	applyQueryOverrides(extra, map[string]string{
		"sni":    sni,
		"fp":     fp,
		"path":   params.Get("path"),
		"host":   params.Get("host"),
		"mode":   params.Get("mode"),
		"method": params.Get("method"),
		"alpn":   params.Get("alpn"),
		"pbk":    params.Get("pbk"),
		"sid":    params.Get("sid"),
		"spx":    params.Get("spx"),
		"flow":   params.Get("flow"),
	})

	applyTLSQueryParams(params, extra)

	if grpcServiceName := firstNonEmpty(
		params.Get("grpc-service-name"),
		params.Get("serviceName"),
		params.Get("service_name"),
		params.Get("grpc_service_name"),
	); grpcServiceName != "" {
		extra["grpc-service-name"] = grpcServiceName
		extra["serviceName"] = grpcServiceName
	}
	if grpcAuthority := firstNonEmpty(
		params.Get("authority"),
		params.Get("grpc-authority"),
		params.Get("grpc_authority"),
	); grpcAuthority != "" {
		extra["authority"] = grpcAuthority
	}
	applyMKCPQueryParams(params, extra)

	extraJSON, _ := json.Marshal(extra)
	thost := u.Hostname()
	return config.ProxyEntry{
		IP:       thost,
		Port:     port,
		Type:     "TROJAN",
		Name:     name,
		Password: password,
		Country:  countryFromNameAndHost(name, thost),
		Extra:    extraJSON,
	}, nil
}

// tryParseNaiveClientConfigMap detects naiveproxy client JSON such as
// {"listen":"socks://127.0.0.1:1080","proxy":"https://user:pass@host:443","log":""}.
func tryParseNaiveClientConfigMap(obj map[string]interface{}) ([]config.ProxyEntry, bool) {
	if asString(obj["protocol"]) != "" || asString(obj["type"]) != "" {
		return nil, false
	}
	if _, ok := obj["outbounds"]; ok {
		return nil, false
	}
	proxyStr := strings.TrimSpace(asString(obj["proxy"]))
	if proxyStr == "" {
		return nil, false
	}
	_, hasListen := obj["listen"]
	_, hasLog := obj["log"]
	onlyProxyKey := len(obj) == 1
	if !hasListen && !hasLog && !onlyProxyKey {
		return nil, false
	}
	low := strings.ToLower(proxyStr)
	if !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "http://") {
		return nil, false
	}
	entry, err := naiveProxyEntryFromProxyURL(proxyStr, obj)
	if err != nil {
		return nil, false
	}
	return []config.ProxyEntry{entry}, true
}

func naiveProxyEntryFromProxyURL(proxyURL string, meta map[string]interface{}) (config.ProxyEntry, error) {
	u, err := url.Parse(proxyURL)
	if err != nil {
		return config.ProxyEntry{}, err
	}
	host := u.Hostname()
	if host == "" {
		return config.ProxyEntry{}, fmt.Errorf("naive proxy URL has no host")
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		if strings.EqualFold(u.Scheme, "http") {
			port = 80
		} else {
			port = 443
		}
	}
	username := u.User.Username()
	password, _ := u.User.Password()
	if username == "" || password == "" {
		return config.ProxyEntry{}, fmt.Errorf("naive proxy URL requires username and password")
	}
	name := "NaiveProxy"
	extra := map[string]interface{}{}
	if meta != nil {
		if listen := strings.TrimSpace(asString(meta["listen"])); listen != "" {
			extra["naive_listen"] = listen
		}
		if s := strings.TrimSpace(asString(meta["log"])); s != "" {
			extra["naive_log"] = s
		}
	}
	params := u.Query()
	if sni := firstNonEmpty(params.Get("sni"), params.Get("host")); sni != "" {
		extra["sni"] = sni
	}
	if parseBoolFlexible(firstNonEmpty(
		params.Get("insecure"),
		params.Get("allowInsecure"),
		params.Get("allow_insecure"),
	)) {
		extra["insecure"] = true
	}
	extraJSON, _ := json.Marshal(extra)
	return config.ProxyEntry{
		IP:       host,
		Port:     port,
		Type:     "NAIVEPROXY",
		Name:     name,
		Username: username,
		Password: password,
		Country:  countryFromNameAndHost(name, host),
		Extra:    extraJSON,
	}, nil
}

func parseNaiveURI(uri string) (config.ProxyEntry, error) {
	raw := strings.TrimSpace(uri)
	var toParse string
	switch {
	case strings.HasPrefix(raw, "naive+https://"):
		toParse = strings.TrimPrefix(raw, "naive+")
	case strings.HasPrefix(raw, "naive://"):
		toParse = strings.Replace(raw, "naive://", "https://", 1)
	default:
		return config.ProxyEntry{}, fmt.Errorf("invalid naive URI")
	}
	u, err := url.Parse(toParse)
	if err != nil {
		return config.ProxyEntry{}, fmt.Errorf("parsing naive URI: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return config.ProxyEntry{}, fmt.Errorf("naive URI has no host")
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		port = 443
	}
	username := u.User.Username()
	password, _ := u.User.Password()
	if username == "" || password == "" {
		return config.ProxyEntry{}, fmt.Errorf("naive URI requires username and password")
	}
	name := "NaiveProxy"
	if u.Fragment != "" {
		name, _ = url.PathUnescape(u.Fragment)
	}
	params := u.Query()
	extra := map[string]interface{}{}
	if sni := firstNonEmpty(
		params.Get("sni"),
		params.Get("serverName"),
		params.Get("server_name"),
		params.Get("peer"),
	); sni != "" {
		extra["sni"] = sni
	}
	if parseBoolFlexible(firstNonEmpty(
		params.Get("insecure"),
		params.Get("allowInsecure"),
		params.Get("allow_insecure"),
	)) {
		extra["insecure"] = true
	}
	extraJSON, _ := json.Marshal(extra)
	return config.ProxyEntry{
		IP:       host,
		Port:     port,
		Type:     "NAIVEPROXY",
		Name:     name,
		Username: username,
		Password: password,
		Country:  countryFromNameAndHost(name, host),
		Extra:    extraJSON,
	}, nil
}

func normalizeHysteria2ObfsType(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "none", "off", "disabled":
		return ""
	default:
		return v
	}
}

func firstValidHysteriaPort(spec string) int {
	for _, part := range strings.Split(spec, ",") {
		lo, _, ok := parsePortRangeSpec(part)
		if ok && lo > 0 {
			return lo
		}
	}
	return 0
}

// splitHysteria2AuthorityPortSpec extracts a Hysteria2 port-range or multi-port
// list embedded in the URI authority (e.g. hy2://auth@host:20000-50000?...) so
// net/url.Parse can parse it without failing on "invalid port". The returned
// URI replaces the multi-port authority suffix with its first valid port.
func splitHysteria2AuthorityPortSpec(normalized string) (rewrittenURI, authorityMport string) {
	const prefix = "hy2://"
	if !strings.HasPrefix(normalized, prefix) {
		return normalized, ""
	}
	rest := normalized[len(prefix):]
	end := strings.IndexAny(rest, "/?#")
	authPart := rest
	tail := ""
	if end >= 0 {
		authPart = rest[:end]
		tail = rest[end:]
	}
	at := strings.LastIndexByte(authPart, '@')
	userinfo := ""
	hostport := authPart
	if at >= 0 {
		userinfo = authPart[:at+1]
		hostport = authPart[at+1:]
	}

	var hostPart, portSpec string
	if strings.HasPrefix(hostport, "[") {
		closeIdx := strings.IndexByte(hostport, ']')
		if closeIdx < 0 {
			return normalized, ""
		}
		hostPart = hostport[:closeIdx+1]
		after := hostport[closeIdx+1:]
		if strings.HasPrefix(after, ":") {
			portSpec = after[1:]
		}
	} else if colon := strings.IndexByte(hostport, ':'); colon >= 0 {
		hostPart = hostport[:colon]
		portSpec = hostport[colon+1:]
	} else {
		return normalized, ""
	}

	if !strings.ContainsAny(portSpec, "-,") {
		return normalized, ""
	}
	firstPort := firstValidHysteriaPort(portSpec)
	if firstPort <= 0 {
		return normalized, ""
	}
	return prefix + userinfo + hostPart + ":" + strconv.Itoa(firstPort) + tail, portSpec
}

func joinJSONStringList(v interface{}) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	arr, ok := asSlice(v)
	if !ok || len(arr) == 0 {
		return ""
	}
	var parts []string
	for _, item := range arr {
		if s := asString(item); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ",")
}

func parseJSONBoolField(v interface{}) (bool, bool) {
	switch t := v.(type) {
	case bool:
		return t, true
	case string:
		if strings.TrimSpace(t) == "" {
			return false, false
		}
		return parseBoolFlexible(t), true
	case float64:
		return t != 0, true
	case int:
		return t != 0, true
	}
	return false, false
}

// parseJSONHysteria2Outbound parses both sing-box-style ("server"/"server_port"/
// "password"/"obfs"/"tls") and Xray-style ("settings"/"streamSettings") JSON
// Hysteria2 outbounds.
func parseJSONHysteria2Outbound(outbound, settings, stream map[string]interface{}, name string) (config.ProxyEntry, bool) {
	if name == "" {
		name = "HYSTERIA2"
	}

	// sing-box-style Hysteria2 outbound
	if host := asString(outbound["server"]); host != "" {
		port := asInt(outbound["server_port"])
		auth := asString(outbound["password"])
		extra := map[string]interface{}{
			"password": auth,
		}
		if upMbps := firstPositiveMbps(outbound, "up_mbps", "upMbps", "up"); upMbps > 0 {
			extra["up_mbps"] = upMbps
		}
		if downMbps := firstPositiveMbps(outbound, "down_mbps", "downMbps", "down"); downMbps > 0 {
			extra["down_mbps"] = downMbps
		}
		var serverPortsSpec string
		if rawPorts, ok := outbound["server_ports"]; ok && rawPorts != nil {
			switch p := rawPorts.(type) {
			case []interface{}:
				var specs []string
				for _, item := range p {
					if s := asString(item); s != "" {
						specs = append(specs, s)
					}
				}
				if len(specs) > 0 {
					extra["server_ports"] = p
					serverPortsSpec = strings.Join(specs, ",")
				}
			case string:
				if strings.TrimSpace(p) != "" {
					extra["mport"] = strings.TrimSpace(p)
					serverPortsSpec = strings.TrimSpace(p)
				}
			}
		}
		if hop := firstNonEmpty(asString(outbound["hop_interval"]), asString(outbound["hopInterval"])); hop != "" {
			extra["hop_interval"] = hop
		}
		if hopMax := firstNonEmpty(asString(outbound["hop_interval_max"]), asString(outbound["hopIntervalMax"])); hopMax != "" {
			extra["hop_interval_max"] = hopMax
		}
		if idle := firstNonEmpty(asString(outbound["idle_timeout"]), asString(outbound["idleTimeout"])); idle != "" {
			extra["idle_timeout"] = idle
		}
		if ka := firstNonEmpty(asString(outbound["keep_alive_period"]), asString(outbound["keepAlivePeriod"])); ka != "" {
			extra["keep_alive_period"] = ka
		}
		if bbr := firstNonEmpty(asString(outbound["bbr_profile"]), asString(outbound["bbrProfile"])); bbr != "" {
			extra["bbr_profile"] = bbr
		}
		if pktSz := asInt(outbound["initial_packet_size"]); pktSz > 0 {
			extra["initial_packet_size"] = pktSz
		} else if pktSz := asInt(outbound["initialPacketSize"]); pktSz > 0 {
			extra["initial_packet_size"] = pktSz
		}
		if dpmtud, ok := parseJSONBoolField(outbound["disable_path_mtu_discovery"]); ok {
			extra["disable_path_mtu_discovery"] = dpmtud
		} else if dpmtud, ok := parseJSONBoolField(outbound["disablePathMTUDiscovery"]); ok {
			extra["disable_path_mtu_discovery"] = dpmtud
		}
		if obfs, ok := asMap(outbound["obfs"]); ok {
			obfsType := normalizeHysteria2ObfsType(asString(obfs["type"]))
			obfsPass := asString(obfs["password"])
			if (obfsType == "salamander" || obfsType == "gecko") && obfsPass != "" {
				extra["obfs_type"] = obfsType
				extra["obfs_password"] = obfsPass
				if obfsType == "gecko" {
					if minSz := asInt(obfs["min_packet_size"]); minSz > 0 {
						extra["gecko_min_packet_size"] = minSz
					}
					if maxSz := asInt(obfs["max_packet_size"]); maxSz > 0 {
						extra["gecko_max_packet_size"] = maxSz
					}
				}
			}
		}
		if tlsObj, ok := asMap(outbound["tls"]); ok {
			if sni := firstNonEmpty(asString(tlsObj["server_name"]), asString(tlsObj["serverName"]), asString(tlsObj["sni"])); sni != "" {
				extra["sni"] = sni
			}
			if ins, ok := parseJSONBoolField(tlsObj["insecure"]); ok && ins {
				extra["insecure"] = true
			}
			if alpn := joinJSONStringList(tlsObj["alpn"]); alpn != "" {
				extra["alpn"] = alpn
			}
			if pin := firstNonEmpty(asString(tlsObj["pinnedPeerCertSha256"]), asString(tlsObj["pinSHA256"]), asString(tlsObj["pin_sha256"])); pin != "" {
				extra["pinnedPeerCertSha256"] = pin
			}
			if rawPubKeys, ok := tlsObj["certificate_public_key_sha256"]; ok && rawPubKeys != nil {
				extra["certificate_public_key_sha256"] = rawPubKeys
			}
		}
		if port <= 0 {
			if fp := firstValidHysteriaPort(serverPortsSpec); fp > 0 {
				port = fp
			} else {
				port = 443
			}
		}
		extraJSON, _ := json.Marshal(extra)
		return config.ProxyEntry{
			IP:       host,
			Port:     port,
			Type:     "HYSTERIA2",
			Name:     name,
			Password: auth,
			Country:  countryFromNameAndHost(name, host),
			Extra:    extraJSON,
		}, host != "" && port > 0
	}

	// Xray-style Hysteria2 outbound
	host := asString(settings["address"])
	port := asInt(settings["port"])

	var auth string
	var upMbps, downMbps int
	if hySettings, ok := asMap(stream["hysteriaSettings"]); ok {
		auth = asString(hySettings["auth"])
		upMbps = firstPositiveMbps(hySettings, "up_mbps", "upMbps", "up")
		downMbps = firstPositiveMbps(hySettings, "down_mbps", "downMbps", "down")
		if bw, ok := asMap(hySettings["bandwidth"]); ok {
			if upMbps == 0 {
				upMbps = firstPositiveMbps(bw, "up_mbps", "upMbps", "up")
			}
			if downMbps == 0 {
				downMbps = firstPositiveMbps(bw, "down_mbps", "downMbps", "down")
			}
		}
	}
	if auth == "" {
		auth = firstNonEmpty(asString(settings["auth"]), asString(settings["password"]))
	}
	if upMbps == 0 {
		upMbps = firstPositiveMbps(settings, "up_mbps", "upMbps", "up")
	}
	if downMbps == 0 {
		downMbps = firstPositiveMbps(settings, "down_mbps", "downMbps", "down")
	}

	extra := map[string]interface{}{}
	extra["password"] = auth
	if upMbps > 0 {
		extra["up_mbps"] = upMbps
	}
	if downMbps > 0 {
		extra["down_mbps"] = downMbps
	}

	finalMask, ok := asMap(stream["finalmask"])
	if !ok {
		finalMask, _ = asMap(stream["finalMask"])
	}
	// Standard Hysteria2 Salamander (and Gecko when explicitly declared as gecko)
	// maps to the core's own UDP obfuscator. A mask chain or Xray-specific
	// salamander packetSize is not mapped here.
	if masks, ok := asSlice(finalMask["udp"]); ok && len(masks) == 1 {
		mask, _ := asMap(masks[0])
		maskSettings, _ := asMap(mask["settings"])
		maskType := normalizeHysteria2ObfsType(asString(mask["type"]))
		password := asString(maskSettings["password"])
		if maskType == "salamander" && password != "" && asString(maskSettings["packetSize"]) == "" {
			extra["obfs_type"] = "salamander"
			extra["obfs_password"] = password
		} else if maskType == "gecko" && password != "" {
			extra["obfs_type"] = "gecko"
			extra["obfs_password"] = password
			if minSz := asInt(maskSettings["minPacketSize"]); minSz > 0 {
				extra["gecko_min_packet_size"] = minSz
			} else if minSz := asInt(maskSettings["min_packet_size"]); minSz > 0 {
				extra["gecko_min_packet_size"] = minSz
			}
			if maxSz := asInt(maskSettings["maxPacketSize"]); maxSz > 0 {
				extra["gecko_max_packet_size"] = maxSz
			} else if maxSz := asInt(maskSettings["max_packet_size"]); maxSz > 0 {
				extra["gecko_max_packet_size"] = maxSz
			}
		}
	}
	quicParams, _ := asMap(finalMask["quicParams"])
	if bbr := firstNonEmpty(asString(quicParams["bbrProfile"]), asString(quicParams["bbr_profile"])); bbr != "" {
		extra["bbr_profile"] = bbr
	}
	if pktSz := asInt(quicParams["initialPacketSize"]); pktSz > 0 {
		extra["initial_packet_size"] = pktSz
	} else if pktSz := asInt(quicParams["initial_packet_size"]); pktSz > 0 {
		extra["initial_packet_size"] = pktSz
	}
	if dpmtud, ok := parseJSONBoolField(quicParams["disablePathMTUDiscovery"]); ok {
		extra["disable_path_mtu_discovery"] = dpmtud
	} else if dpmtud, ok := parseJSONBoolField(quicParams["disable_path_mtu_discovery"]); ok {
		extra["disable_path_mtu_discovery"] = dpmtud
	}
	udpHop, _ := asMap(quicParams["udpHop"])
	if ports := asString(udpHop["ports"]); ports != "" {
		extra["mport"] = ports
		extra["hop_interval"] = asString(udpHop["interval"])
		if port <= 0 {
			if fp := firstValidHysteriaPort(ports); fp > 0 {
				port = fp
			}
		}
	}

	if tls, ok := asMap(stream["tlsSettings"]); ok {
		if sni := asString(tls["serverName"]); sni != "" {
			extra["sni"] = sni
		}
		if fp := asString(tls["fingerprint"]); fp != "" {
			extra["fp"] = fp
		}
		if alpn := joinJSONStringList(tls["alpn"]); alpn != "" {
			extra["alpn"] = alpn
		}
		if pin := firstNonEmpty(asString(tls["pinnedPeerCertSha256"]), asString(tls["pinSHA256"]), asString(tls["pin_sha256"])); pin != "" {
			extra["pinnedPeerCertSha256"] = pin
		}
		if ins, ok := parseJSONBoolField(tls["allowInsecure"]); ok {
			extra["insecure"] = ins
		} else if ins, ok := parseJSONBoolField(tls["insecure"]); ok {
			extra["insecure"] = ins
		}
	}

	extraJSON, _ := json.Marshal(extra)
	return config.ProxyEntry{
		IP:       host,
		Port:     port,
		Type:     "HYSTERIA2",
		Name:     name,
		Password: auth,
		Country:  countryFromNameAndHost(name, host),
		Extra:    extraJSON,
	}, host != "" && port > 0
}

func parseHysteria2URI(uri string) (config.ProxyEntry, error) {
	normalized := uri
	if strings.HasPrefix(normalized, "hysteria2://") {
		normalized = strings.Replace(normalized, "hysteria2://", "hy2://", 1)
	}
	rewritten, authorityMport := splitHysteria2AuthorityPortSpec(normalized)
	u, err := url.Parse(strings.Replace(rewritten, "hy2://", "http://", 1))
	if err != nil {
		return config.ProxyEntry{}, fmt.Errorf("parsing Hysteria2 URI: %w", err)
	}

	port, _ := strconv.Atoi(u.Port())
	if port <= 0 {
		port = 443
	}
	name := "Hysteria2"
	if u.Fragment != "" {
		if unescaped, err := url.PathUnescape(u.Fragment); err == nil {
			name = unescaped
		} else {
			name = u.Fragment
		}
	}

	auth := ""
	if u.User != nil {
		auth = u.User.Username()
		if pass, hasPass := u.User.Password(); hasPass {
			auth = auth + ":" + pass
		}
	}

	params := u.Query()
	insecure := parseBoolFlexible(firstNonEmpty(
		params.Get("insecure"),
		params.Get("allowInsecure"),
		params.Get("allow_insecure"),
	))
	obfsType := normalizeHysteria2ObfsType(params.Get("obfs"))
	obfsPassword := firstNonEmpty(
		params.Get("obfs-password"),
		params.Get("obfs_password"),
		params.Get("obfsPassword"),
	)
	if obfsType == "" {
		obfsPassword = ""
	}
	extra := map[string]interface{}{
		"password": auth,
		"sni": firstNonEmpty(
			params.Get("sni"),
			params.Get("peer"),
			params.Get("serverName"),
			params.Get("server_name"),
		),
		"alpn":          params.Get("alpn"),
		"insecure":      insecure,
		"obfs_type":     obfsType,
		"obfs_password": obfsPassword,
		"mport":         firstNonEmpty(params.Get("mport"), params.Get("ports"), authorityMport),
		"hop_interval":  firstNonEmpty(params.Get("hop-interval"), params.Get("hop_interval"), params.Get("hopInterval")),
	}
	if pin := firstNonEmpty(
		params.Get("pinSHA256"),
		params.Get("pinsha256"),
		params.Get("pin_sha256"),
		params.Get("pinnedPeerCertSha256"),
	); pin != "" {
		extra["pinnedPeerCertSha256"] = pin
	}
	if upMbps := parseHysteriaMbps(firstNonEmpty(params.Get("upmbps"), params.Get("up_mbps"), params.Get("up"))); upMbps > 0 {
		extra["up_mbps"] = upMbps
	}
	if downMbps := parseHysteriaMbps(firstNonEmpty(params.Get("downmbps"), params.Get("down_mbps"), params.Get("down"))); downMbps > 0 {
		extra["down_mbps"] = downMbps
	}
	if bbr := firstNonEmpty(params.Get("bbr-profile"), params.Get("bbr_profile"), params.Get("bbrProfile")); bbr != "" {
		extra["bbr_profile"] = bbr
	}

	extraJSON, _ := json.Marshal(extra)
	host := u.Hostname()
	return config.ProxyEntry{
		IP:       host,
		Port:     port,
		Type:     "HYSTERIA2",
		Name:     name,
		Password: auth,
		Country:  countryFromNameAndHost(name, host),
		Extra:    extraJSON,
	}, nil
}

// firstPositiveMbps returns the first positive Mbps value across the given keys
// in m, accepting numeric JSON values as well as strings like "100" or "100 mbps".
func firstPositiveMbps(m map[string]interface{}, keys ...string) int {
	if m == nil {
		return 0
	}
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case int:
			if t > 0 {
				return t
			}
		case int64:
			if t > 0 {
				return int(t)
			}
		case float64:
			if t > 0 {
				return int(t)
			}
		case json.Number:
			if n, err := t.Int64(); err == nil && n > 0 {
				return int(n)
			}
		case string:
			if n := parseHysteriaMbps(t); n > 0 {
				return n
			}
		}
	}
	return 0
}

// parseHysteriaMbps parses a Hysteria2 bandwidth string (e.g. "100", "100 mbps")
// into a positive integer Mbps count, returning 0 for invalid or non-positive values.
func parseHysteriaMbps(raw string) int {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0
	}
	for _, suffix := range []string{"mbps", "mb/s", "mbit/s", "m"} {
		if strings.HasSuffix(s, suffix) {
			s = strings.TrimSpace(strings.TrimSuffix(s, suffix))
			break
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func parseWireGuardURI(uri string) (config.ProxyEntry, error) {
	u, err := url.Parse(strings.Replace(uri, "wg://", "http://", 1))
	if err != nil {
		return config.ProxyEntry{}, fmt.Errorf("parsing WireGuard URI: %w", err)
	}
	port, _ := strconv.Atoi(u.Port())
	name := "WireGuard"
	if u.Fragment != "" {
		name, _ = url.PathUnescape(u.Fragment)
	}
	params := u.Query()
	password, _ := u.User.Password()
	privateKey := u.User.Username()
	if privateKey == "" {
		privateKey = params.Get("private_key")
		if privateKey == "" {
			privateKey = params.Get("privateKey")
		}
	}
	extra := map[string]interface{}{
		"private_key": privateKey,
		"public_key":  firstNonEmpty(params.Get("public_key"), params.Get("publicKey")),
		"address":     splitCSV(params.Get("address")),
		"allowed_ips": splitCSV(firstNonEmpty(params.Get("allowed_ips"), params.Get("allowedIps"))),
	}
	if psk := firstNonEmpty(password, params.Get("pre_shared_key"), params.Get("preSharedKey")); psk != "" {
		extra["pre_shared_key"] = psk
	}
	if mtu := strings.TrimSpace(firstNonEmpty(params.Get("mtu"), params.Get("MTU"))); mtu != "" {
		if v, convErr := strconv.Atoi(mtu); convErr == nil {
			extra["mtu"] = v
		}
	}
	extraJSON, _ := json.Marshal(extra)
	host := u.Hostname()
	return config.ProxyEntry{
		IP:      host,
		Port:    port,
		Type:    "WIREGUARD",
		Name:    name,
		Country: countryFromNameAndHost(name, host),
		Extra:   extraJSON,
	}, nil
}




func parseAmneziaWGURI(uri string) (config.ProxyEntry, error) {
	u, err := url.Parse(strings.Replace(uri, "awg://", "http://", 1))
	if err != nil {
		return config.ProxyEntry{}, fmt.Errorf("parsing AmneziaWG URI: %w", err)
	}
	port, _ := strconv.Atoi(u.Port())
	name := "AmneziaWG"
	if u.Fragment != "" {
		name, _ = url.PathUnescape(u.Fragment)
	}
	params := u.Query()
	password, _ := u.User.Password()
	username := u.User.Username()

	privateKey := params.Get("private_key")
	if privateKey == "" {
		privateKey = params.Get("privateKey")
	}
	publicKey := firstNonEmpty(params.Get("public_key"), params.Get("publicKey"))

	// If one is missing, fallback to username
	if privateKey == "" {
		privateKey = username
	} else if publicKey == "" {
		publicKey = username
	}

	extra := map[string]interface{}{
		"private_key": privateKey,
		"public_key":  publicKey,
		"address":     splitCSV(params.Get("address")),
		"allowed_ips": splitCSV(firstNonEmpty(params.Get("allowed_ips"), params.Get("allowedIps"))),
	}
	if psk := firstNonEmpty(password, params.Get("pre_shared_key"), params.Get("preSharedKey")); psk != "" {
		extra["pre_shared_key"] = psk
	}
	if mtu := strings.TrimSpace(firstNonEmpty(params.Get("mtu"), params.Get("MTU"))); mtu != "" {
		if v, convErr := strconv.Atoi(mtu); convErr == nil {
			extra["mtu"] = v
		}
	}

	// Amnezia-specific obfuscation parameters.
	// Use case-insensitive lookup because AmneziaVPN clients emit
	// capitalized keys (Jc, Jmin, S1, H1, …) while other generators
	// use lowercase (jc, jmin, s1, h1, …).
	amnezia := map[string]interface{}{}
	amneziaIntKeys := []string{"jc", "jmin", "jmax", "s1", "s2", "s3", "s4"}
	for _, k := range amneziaIntKeys {
		if v := strings.TrimSpace(getQueryParamCI(params, k)); v != "" {
			if n, convErr := strconv.ParseInt(v, 10, 64); convErr == nil {
				amnezia[k] = n
			}
		}
	}
	// H1-H4 may be either a single uint32 (AWG 1.0) or a "low-high" range
	// string (AWG 2.0). Keep the raw string so amneziaFromExtra can pick a
	// random value within the range at engine build time.
	amneziaHeaderKeys := []string{"h1", "h2", "h3", "h4"}
	for _, k := range amneziaHeaderKeys {
		if v := strings.TrimSpace(getQueryParamCI(params, k)); v != "" {
			amnezia[k] = v
		}
	}
	amneziaStringKeys := []string{"i1", "i2", "i3", "i4", "i5"}
	for _, k := range amneziaStringKeys {
		if v := strings.TrimSpace(getQueryParamCI(params, k)); v != "" {
			amnezia[k] = v
		}
	}
	// AmneziaWG 3.0 device knobs. getQueryParamCI only folds case, but these
	// keys also vary by separator (HeaderProtectionKey in links generated
	// from an .conf vs header_protection_key in JSON-shaped links), so match
	// on the normalized form.
	for _, k := range awg3Keys {
		for rawKey, vals := range params {
			if len(vals) == 0 || normalizeAWGKey(rawKey) != normalizeAWGKey(k) {
				continue
			}
			if v := strings.TrimSpace(vals[0]); v != "" {
				amnezia[k] = v
			}
			break
		}
	}
	for _, k := range awg31Keys {
		for rawKey, vals := range params {
			if len(vals) == 0 || normalizeAWGKey(rawKey) != normalizeAWGKey(k) {
				continue
			}
			if v := strings.TrimSpace(vals[0]); v != "" {
				amnezia[k] = v
			}
			break
		}
	}
	if len(amnezia) > 0 {
		extra["amnezia"] = amnezia
	}

	extraJSON, _ := json.Marshal(extra)
	host := u.Hostname()
	return config.ProxyEntry{
		IP:      host,
		Port:    port,
		Type:    "AMNEZIAWG",
		Name:    name,
		Country: countryFromNameAndHost(name, host),
		Extra:   extraJSON,
	}, nil
}

// mergeURLEmbeddedExtra merges the ?extra={...} JSON blob a link may carry into
// dst. Shared between vless:// and trojan:// — nothing about it is
// VLESS-specific, both links use the same query convention for smuggling
// extra node knobs past their own fixed parameter sets.
func mergeURLEmbeddedExtra(dst map[string]interface{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	var inner map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &inner); err != nil {
		dec, err2 := url.QueryUnescape(raw)
		if err2 != nil || dec == raw {
			return
		}
		if err := json.Unmarshal([]byte(dec), &inner); err != nil {
			return
		}
	}
	if inner == nil {
		return
	}
	for k, v := range inner {
		dst[k] = v
	}
	normalizeVLESSExtraPadding(dst)
}


// vlessEncryptionSegmentIsKey reports whether seg is a valid key segment of a
// VLESS Encryption handshake string: base64.RawURLEncoding data of exactly 32
// or 1184 bytes, the two lengths parseClientEncryption (protocol/vless/outbound.go)
// accepts. Lives here (rather than in outbound.go, where vlessEncryptionFromExtra
// calls it) because this file already imports encoding/base64.
func vlessEncryptionSegmentIsKey(seg string) bool {
	data, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return false
	}
	return len(data) == 32 || len(data) == 1184
}

func normalizeVLESSExtraPadding(extra map[string]interface{}) {
	if stringFromExtraValue(extra["x_padding_bytes"]) != "" {
		return
	}
	if s := stringFromExtraValue(extra["xPaddingBytes"]); s != "" {
		extra["x_padding_bytes"] = s
	}
}

func stringFromExtraValue(v interface{}) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	default:
		return fmt.Sprint(v)
	}
}

func base64Decode(s string) (string, error) {
	s = strings.TrimSpace(s)
	for _, enc := range [](*base64.Encoding){base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		if decoded, err := enc.DecodeString(s); err == nil {
			return string(decoded), nil
		}
	}
	return "", fmt.Errorf("not valid base64")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func splitCSV(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		n := strings.TrimSpace(p)
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

func toInt(v interface{}) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	case int:
		return n
	default:
		return 0
	}
}

func parseBoolFlexible(v string) bool {
	b, _ := parseBoolFlexibleOK(v)
	return b
}

// parseBoolFlexibleOK is parseBoolFlexible's truth table plus its explicit-false
// counterpart, and it reports whether the spelling was recognized at all. A
// query knob needs that third state: an unrecognized value must leave the key
// unset rather than silently mean "false".
func parseBoolFlexibleOK(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// StripLeadingFlagEmoji splits "🇷🇺 impVPN Auto" into ("🇷🇺", "impVPN Auto").
// Returns ("", s) when the string does not start with a regional-indicator pair.
func StripLeadingFlagEmoji(s string) (emoji, rest string) {
	s = strings.TrimSpace(s)
	r1, w1 := utf8.DecodeRuneInString(s)
	if r1 == utf8.RuneError || w1 == 0 || r1 < riMin || r1 > riMax {
		return "", s
	}
	r2, w2 := utf8.DecodeRuneInString(s[w1:])
	if r2 == utf8.RuneError || w2 == 0 || r2 < riMin || r2 > riMax {
		return "", s
	}
	return s[:w1+w2], strings.TrimSpace(s[w1+w2:])
}

// nameBaseParts strips the leading flag emoji, then returns the trimmed remainder.
// It also removes any explicit separator suffix (" | …", " – …", " — …", " - …").
func nameBaseParts(raw string) string {
	_, base := StripLeadingFlagEmoji(raw)
	for _, sep := range []string{" | ", " – ", " — ", " - "} {
		if idx := strings.Index(base, sep); idx > 0 {
			return strings.TrimSpace(base[:idx])
		}
	}
	return base
}

// lcpRunes returns the longest common UTF-8 prefix of a and b.
func lcpRunes(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	// Walk back to a valid UTF-8 boundary.
	for i > 0 && !utf8.RuneStart(a[i-1]) {
		i--
	}
	return a[:i]
}

// trimAutoName removes trailing spaces and common separator characters so that
// e.g. "impVPN Auto " → "impVPN Auto".
func trimAutoName(s string) string {
	return strings.TrimRight(s, " \t|-–—")
}

// ExtractAutoGroupName returns the shared base name and true when every entry
// shares the same base name after stripping a leading flag emoji and any
// " | suffix" variant. Returns ("", false) when names differ or are empty.
//
// Two detection strategies are tried in order:
//  1. Exact match after separator-suffix stripping  ("impVPN Auto | VLESS" → "impVPN Auto").
//  2. Longest-common-prefix across all raw base names ("impVPN Auto VLESS" and
//     "impVPN Auto HYSTERIA2" → "impVPN Auto"). The LCP must be ≥ 3 runes.
func ExtractAutoGroupName(entries []config.ProxyEntry) (string, bool) {
	if len(entries) == 0 {
		return "", false
	}

	bases := make([]string, len(entries))
	for i, e := range entries {
		bases[i] = nameBaseParts(e.Name)
	}

	// Strategy 1: exact match after separator stripping.
	first := bases[0]
	if first != "" {
		allSame := true
		for _, b := range bases[1:] {
			if b != first {
				allSame = false
				break
			}
		}
		if allSame {
			return first, true
		}
	}

	// Strategy 2: longest common prefix of raw (flag-stripped) base names.
	rawBases := make([]string, len(entries))
	for i, e := range entries {
		_, rawBases[i] = StripLeadingFlagEmoji(e.Name)
	}
	lcp := rawBases[0]
	for _, b := range rawBases[1:] {
		lcp = lcpRunes(lcp, b)
		if lcp == "" {
			break
		}
	}
	lcp = trimAutoName(lcp)
	if utf8.RuneCountInString(lcp) >= 3 {
		return lcp, true
	}

	return "", false
}

// AllSameBaseName returns true when every entry shares the same non-emoji name part.
func AllSameBaseName(entries []config.ProxyEntry) bool {
	_, ok := ExtractAutoGroupName(entries)
	return ok
}

// isSubscriptionPlaceholderHost reports addresses used by providers as
// non-routable placeholders for section headers (not real upstreams).
func isSubscriptionPlaceholderHost(ip string) bool {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return false
	}
	ip = strings.TrimPrefix(strings.TrimSuffix(ip, "]"), "[")
	parsed := net.ParseIP(ip)
	return parsed != nil && parsed.IsUnspecified()
}

// FinalizeSubscriptionEntries turns placeholder-host rows into SECTION labels
// so they stay in list order but are never used as real outbounds. Other
// entries are returned unchanged.
func FinalizeSubscriptionEntries(entries []config.ProxyEntry) []config.ProxyEntry {
	out := make([]config.ProxyEntry, len(entries))
	for i, e := range entries {
		if strings.EqualFold(strings.TrimSpace(e.Type), "SECTION") ||
			isSubscriptionPlaceholderHost(e.IP) {
			out[i] = normalizeSectionEntry(e)
			continue
		}
		out[i] = e
	}
	return out
}

func normalizeSectionEntry(e config.ProxyEntry) config.ProxyEntry {
	e.Type = "SECTION"
	e.IP = ""
	e.Port = 0
	e.Username = ""
	e.Password = ""
	e.Extra = nil
	e.URI = ""
	return e
}
