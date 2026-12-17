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

import "strings"

// normalizeSingBoxOutbound rewrites a sing-box-shaped outbound into the xray
// shape parseJSONOutbound reads, plus preserves sing-box-specific knobs
// (xhttp download/obfs, TLS fragment/spoof/ECH/SPKI pins, gRPC timeouts,
// multiplex, packet_encoding, SIP003 plugins) so they reach the outbound
// builder intact.
//
// Untouched:
//   - hysteria2, naive, wireguard and amneziawg, whose branches already read
//     sing-box fields directly;
//   - anything that already carries `settings` (xray-shaped);
//   - anything without `server` or `server_port`.
func normalizeSingBoxOutbound(protocol string, outbound map[string]interface{}) map[string]interface{} {
	switch protocol {
	case "vless", "vmess", "trojan", "shadowsocks", "ss":
	default:
		return outbound
	}
	if _, ok := asMap(outbound["settings"]); ok {
		return outbound
	}
	host := asString(outbound["server"])
	port := asInt(outbound["server_port"])
	if host == "" || port == 0 {
		return outbound
	}

	settings := map[string]interface{}{}
	switch protocol {
	case "vless", "vmess":
		user := map[string]interface{}{}
		if id := asString(outbound["uuid"]); id != "" {
			user["id"] = id
		}
		if flow := asString(outbound["flow"]); flow != "" {
			user["flow"] = flow
		}
		if enc := asString(outbound["encryption"]); enc != "" {
			user["encryption"] = enc
		}
		if protocol == "vmess" {
			if sec := asString(outbound["security"]); sec != "" {
				user["security"] = sec
			}
			if aid, ok := outbound["alter_id"]; ok {
				user["alterId"] = aid
			}
		}
		settings["vnext"] = []interface{}{map[string]interface{}{
			"address": host,
			"port":    port,
			"users":   []interface{}{user},
		}}
	case "trojan":
		settings["servers"] = []interface{}{map[string]interface{}{
			"address":  host,
			"port":     port,
			"password": asString(outbound["password"]),
		}}
	case "shadowsocks", "ss":
		srv := map[string]interface{}{
			"address":  host,
			"port":     port,
			"password": asString(outbound["password"]),
			"method":   asString(outbound["method"]),
		}
		if plugin := asString(outbound["plugin"]); plugin != "" {
			srv["plugin"] = plugin
		}
		if pluginOpts := asString(outbound["plugin_opts"]); pluginOpts != "" {
			srv["plugin_opts"] = pluginOpts
		}
		settings["servers"] = []interface{}{srv}
	}

	out := make(map[string]interface{}, len(outbound)+2)
	for k, v := range outbound {
		out[k] = v
	}
	out["settings"] = settings
	if stream := singBoxStreamSettings(outbound); len(stream) > 0 {
		out["streamSettings"] = stream
	}
	return out
}

func singBoxStreamSettings(outbound map[string]interface{}) map[string]interface{} {
	stream := map[string]interface{}{}

	if transport, ok := asMap(outbound["transport"]); ok {
		kind := strings.ToLower(asString(transport["type"]))
		if kind != "" {
			stream["network"] = kind
		}
		switch kind {
		case "ws", "websocket":
			ws := map[string]interface{}{}
			if p := asString(transport["path"]); p != "" {
				ws["path"] = p
			}
			if headers := singBoxHeaderMap(transport["headers"]); len(headers) > 0 {
				ws["headers"] = headers
			}
			if v, ok := transport["max_early_data"]; ok && v != nil {
				ws["max_early_data"] = v
			}
			if h := asString(transport["early_data_header_name"]); h != "" {
				ws["early_data_header_name"] = h
			}
			if len(ws) > 0 {
				stream["wsSettings"] = ws
			}
		case "httpupgrade":
			hu := map[string]interface{}{}
			if p := asString(transport["path"]); p != "" {
				hu["path"] = p
			}
			if h := asString(transport["host"]); h != "" {
				hu["host"] = h
			}
			if headers := singBoxHeaderMap(transport["headers"]); len(headers) > 0 {
				hu["headers"] = headers
			}
			if len(hu) > 0 {
				stream["httpupgradeSettings"] = hu
			}
		case "http", "h2":
			httpCfg := map[string]interface{}{}
			if p := asString(transport["path"]); p != "" {
				httpCfg["path"] = p
			}
			if h, ok := transport["host"]; ok && h != nil {
				httpCfg["host"] = h
			}
			if m := asString(transport["method"]); m != "" {
				httpCfg["method"] = m
			}
			if headers := singBoxHeaderMap(transport["headers"]); len(headers) > 0 {
				httpCfg["headers"] = headers
			}
			if len(httpCfg) > 0 {
				stream["httpSettings"] = httpCfg
			}
		case "grpc":
			grpc := map[string]interface{}{}
			if sn := asString(transport["service_name"]); sn != "" {
				grpc["serviceName"] = sn
			}
			if v := asString(transport["idle_timeout"]); v != "" {
				grpc["idle_timeout"] = v
			}
			if v := asString(transport["ping_timeout"]); v != "" {
				grpc["ping_timeout"] = v
			}
			if p, ok := transport["permit_without_stream"].(bool); ok && p {
				grpc["permit_without_stream"] = true
			}
			if len(grpc) > 0 {
				stream["grpcSettings"] = grpc
			}
		case "xhttp", "splithttp":
			xhttp := map[string]interface{}{}
			extraMap := map[string]interface{}{}
			for k, v := range transport {
				switch k {
				case "type":
					continue
				case "path", "host", "mode":
					xhttp[k] = v
				default:
					extraMap[k] = v
				}
			}
			if len(extraMap) > 0 {
				xhttp["extra"] = extraMap
			}
			if len(xhttp) > 0 {
				stream["xhttpSettings"] = xhttp
			}
		case "mkcp", "kcp":
			kcp := map[string]interface{}{}
			if seed := asString(transport["seed"]); seed != "" {
				kcp["seed"] = seed
			}
			if ht := asString(transport["header_type"]); ht != "" {
				kcp["header"] = map[string]interface{}{"type": ht}
			}
			for _, pair := range [][2]string{
				{"mtu", "mtu"},
				{"tti", "tti"},
				{"uplink_capacity", "uplinkCapacity"},
				{"downlink_capacity", "downlinkCapacity"},
				{"read_buffer_size", "readBufferSize"},
				{"write_buffer_size", "writeBufferSize"},
			} {
				if n := asInt(transport[pair[0]]); n > 0 {
					kcp[pair[1]] = n
				}
			}
			if c, ok := transport["congestion"].(bool); ok && c {
				kcp["congestion"] = true
			}
			if len(kcp) > 0 {
				stream["kcpSettings"] = kcp
			}
		}
	}

	if tlsMap, ok := asMap(outbound["tls"]); ok {
		if enabled, _ := tlsMap["enabled"].(bool); enabled {
			sni := asString(tlsMap["server_name"])
			fingerprint := ""
			if utls, ok := asMap(tlsMap["utls"]); ok {
				if en, hasEn := utls["enabled"].(bool); !hasEn || en {
					fingerprint = asString(utls["fingerprint"])
				}
			}

			tlsSettings := map[string]interface{}{}
			if sni != "" {
				tlsSettings["serverName"] = sni
			}
			if fingerprint != "" {
				tlsSettings["fingerprint"] = fingerprint
			}
			if alpn, ok := asSlice(tlsMap["alpn"]); ok && len(alpn) > 0 {
				tlsSettings["alpn"] = alpn
			} else if alpnStr := asString(tlsMap["alpn"]); alpnStr != "" {
				tlsSettings["alpn"] = alpnStr
			}
			if insecure, ok := tlsMap["insecure"].(bool); ok {
				tlsSettings["allowInsecure"] = insecure
			}
			for _, k := range []string{
				"min_version", "max_version", "cipher_suites", "curve_preferences",
				"disable_sni", "fragment", "fragment_fallback_delay", "record_fragment",
				"spoof", "spoof_method", "ech", "certificate_public_key_sha256",
			} {
				if v, ok := tlsMap[k]; ok && v != nil {
					tlsSettings[k] = v
				}
			}
			stream["tlsSettings"] = tlsSettings

			reality, hasReality := asMap(tlsMap["reality"])
			realityOn := false
			if hasReality {
				realityOn, _ = reality["enabled"].(bool)
			}
			if realityOn {
				r := map[string]interface{}{}
				if sni != "" {
					r["serverName"] = sni
				}
				if pbk := asString(reality["public_key"]); pbk != "" {
					r["publicKey"] = pbk
				}
				if sid := asString(reality["short_id"]); sid != "" {
					r["shortId"] = sid
				}
				if fingerprint != "" {
					r["fingerprint"] = fingerprint
				}
				stream["security"] = "reality"
				stream["realitySettings"] = r
			} else {
				stream["security"] = "tls"
			}
		}
	}

	return stream
}

// singBoxHeaderMap flattens sing-box's badoption.HTTPHeader (string or []string
// values) into a map[string]interface{} of single string values.
func singBoxHeaderMap(raw interface{}) map[string]interface{} {
	headers, ok := asMap(raw)
	if !ok || len(headers) == 0 {
		return nil
	}
	out := make(map[string]interface{}, len(headers))
	for k, v := range headers {
		switch t := v.(type) {
		case string:
			if strings.TrimSpace(t) != "" {
				out[k] = strings.TrimSpace(t)
			}
		case []interface{}:
			if len(t) > 0 {
				if s := asString(t[0]); s != "" {
					out[k] = s
				}
			}
		}
	}
	return out
}
