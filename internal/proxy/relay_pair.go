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
	"encoding/json"
	"strings"

	"resultproxy-wails/internal/config"
)

// RelayEndpointsExtraKey stores failover relay endpoints inside a normal
// ProxyEntry's Extra JSON object so a dual-relay cascade profile behaves as a
// regular VLESS/HYSTERIA2 server rather than an AUTO group.
const RelayEndpointsExtraKey = "relay_endpoints"

// RelayEndpoint holds one concrete relay endpoint in a failover pair.
type RelayEndpoint struct {
	IP       string          `json:"ip"`
	Port     int             `json:"port"`
	Type     string          `json:"type"`
	Username string          `json:"username,omitempty"`
	Password string          `json:"password,omitempty"`
	URI      string          `json:"uri,omitempty"`
	Extra    json.RawMessage `json:"extra,omitempty"`
}

func hasCascadeWord(name string) bool {
	for _, word := range strings.Fields(name) {
		if strings.EqualFold(word, "Каскад") || strings.EqualFold(word, "Cascade") {
			return true
		}
	}
	return false
}

// IsRelayFailoverGroup reports whether g represents a single concrete cascade
// server backed by a small failover pair/set of relays (e.g. "🇳🇱 Нидерланды |
// Каскад XHTTP" with RU-01 + RU-02) rather than a general AUTO pool.
//
// True AUTO pools (like "⚡ Авто", "⚡ Авто | Каскад", or third-party country
// auto-balancers without "Каскад"/"Cascade") keep Type "AUTO".
func IsRelayFailoverGroup(g AutoGroup) bool {
	if len(g.Members) < 2 || len(g.Members) > 4 {
		return false
	}
	_, base := StripLeadingFlagEmoji(g.Name)
	if containsWordAuto(base) || !hasCascadeWord(g.Name) {
		return false
	}
	proto := strings.ToUpper(strings.TrimSpace(g.Members[0].Type))
	if proto == "" || proto == "AUTO" || proto == "SECTION" {
		return false
	}
	for _, m := range g.Members {
		if strings.ToUpper(strings.TrimSpace(m.Type)) != proto {
			return false
		}
		if strings.TrimSpace(m.IP) == "" {
			return false
		}
	}
	return true
}

func stripRelayEndpointsFromExtra(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	if _, ok := m[RelayEndpointsExtraKey]; !ok {
		return raw
	}
	delete(m, RelayEndpointsExtraKey)
	if len(m) == 0 {
		return nil
	}
	cleaned, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return cleaned
}

// BuildRelayPairEntry collapses a relay failover AutoGroup into one regular
// ProxyEntry carrying the concrete protocol of its primary member plus all
// relay endpoints inside Extra["relay_endpoints"].
func BuildRelayPairEntry(g AutoGroup, id, subURL, providerName string) config.ProxyEntry {
	primary := g.Members[0]
	endpoints := make([]RelayEndpoint, 0, len(g.Members))
	for _, m := range g.Members {
		endpoints = append(endpoints, RelayEndpoint{
			IP:       m.IP,
			Port:     m.Port,
			Type:     m.Type,
			Username: m.Username,
			Password: m.Password,
			URI:      m.URI,
			Extra:    stripRelayEndpointsFromExtra(m.Extra),
		})
	}

	extraMap := make(map[string]interface{})
	if len(primary.Extra) > 0 {
		_ = json.Unmarshal(primary.Extra, &extraMap)
	}
	extraMap[RelayEndpointsExtraKey] = endpoints
	extraRaw, _ := json.Marshal(extraMap)

	country := CountryFromDisplayName(g.Name)
	if country == "" {
		country = primary.Country
	}

	return config.ProxyEntry{
		ID:              id,
		Name:            g.Name,
		IP:              primary.IP,
		Port:            primary.Port,
		Type:            primary.Type,
		Username:        primary.Username,
		Password:        primary.Password,
		URI:             primary.URI,
		Country:         country,
		SubscriptionURL: subURL,
		Provider:        providerName,
		Extra:           json.RawMessage(extraRaw),
	}
}

// RelayEntriesFromEntry extracts the individual relay endpoints from a
// dual-relay ProxyEntry. Returns nil when the entry is a plain single server.
func RelayEntriesFromEntry(e config.ProxyEntry) []config.ProxyEntry {
	if len(e.Extra) == 0 {
		return nil
	}
	var wrapper struct {
		Endpoints []RelayEndpoint `json:"relay_endpoints"`
	}
	if err := json.Unmarshal(e.Extra, &wrapper); err != nil || len(wrapper.Endpoints) < 2 {
		return nil
	}
	out := make([]config.ProxyEntry, 0, len(wrapper.Endpoints))
	for _, ep := range wrapper.Endpoints {
		if strings.TrimSpace(ep.IP) == "" {
			continue
		}
		typ := strings.TrimSpace(ep.Type)
		if typ == "" {
			typ = e.Type
		}
		out = append(out, config.ProxyEntry{
			ID:              e.ID,
			Name:            e.Name,
			IP:              ep.IP,
			Port:            ep.Port,
			Type:            typ,
			Username:        ep.Username,
			Password:        ep.Password,
			URI:             ep.URI,
			Country:         e.Country,
			SubscriptionURL: e.SubscriptionURL,
			Provider:        e.Provider,
			Extra:           stripRelayEndpointsFromExtra(ep.Extra),
		})
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// HasRelayEndpoints reports whether e carries multiple failover relay endpoints.
func HasRelayEndpoints(e config.ProxyEntry) bool {
	return len(RelayEntriesFromEntry(e)) >= 2
}
