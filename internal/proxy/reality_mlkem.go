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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"resultproxy-wails/internal/config"
)

// The X25519MLKEM768 key share pushes a Reality ClientHello past one TCP
// segment, and some networks drop the second segment. Servers on Xray-core
// >= v26.9.8, on the other hand, refuse a ClientHello without it. Which of the
// two a node needs is learned per node and persisted by SHA-256 hash so
// subsequent launches connect in 0ms without leaking server addresses to disk.
var realityMLKEM = struct {
	sync.Mutex
	m         map[string]bool
	cachePath string
}{m: map[string]bool{}}

const (
	realityMLKEMConnectBudget = 8 * time.Second
	realityMLKEMCacheFileName = "reality_mlkem.json"
)

func realityMLKEMHashedKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

// LoadRealityMLKEMCache loads previously learned Reality MLKEM choices from
// dataDir/reality_mlkem.json. Only SHA-256 key prefixes are stored on disk so
// no server IP or domain is ever written in plaintext. Safe to call repeatedly.
func LoadRealityMLKEMCache(dataDir string) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return
	}
	path := filepath.Join(dataDir, realityMLKEMCacheFileName)
	realityMLKEM.Lock()
	if realityMLKEM.cachePath == path {
		realityMLKEM.Unlock()
		return
	}
	realityMLKEM.Unlock()

	data, err := os.ReadFile(path)
	var disk map[string]bool
	if err == nil {
		_ = json.Unmarshal(data, &disk)
	}
	realityMLKEM.Lock()
	realityMLKEM.cachePath = path
	for k, v := range disk {
		if _, exists := realityMLKEM.m[k]; !exists {
			realityMLKEM.m[k] = v
		}
	}
	realityMLKEM.Unlock()
}

func persistRealityMLKEMCache(path string, snapshot map[string]bool) {
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func realityNodeKey(proxy ProxyConfig) string {
	switch strings.ToLower(strings.TrimSpace(proxy.Type)) {
	case "vless", "vmess", "trojan":
	default:
		return ""
	}
	extra := parseExtra(proxy)
	pbk := getStringField(extra, "pbk", getStringField(extra, "publicKey", getStringField(extra, "public_key", "")))
	if pbk == "" {
		return ""
	}
	return fmt.Sprintf("%s:%d|%s|%s", strings.ToLower(proxy.IP), proxy.Port, pbk, normalizeRealityShortID(getStringField(extra, "sid", "")))
}

func knownRealityMLKEM(key string) (need, known bool) {
	realityMLKEM.Lock()
	defer realityMLKEM.Unlock()
	if need, known = realityMLKEM.m[key]; known {
		return need, true
	}
	if need, known = realityMLKEM.m[realityMLKEMHashedKey(key)]; known {
		return need, true
	}
	return false, false
}

func rememberRealityMLKEM(key string, need bool) {
	hk := realityMLKEMHashedKey(key)
	realityMLKEM.Lock()
	prev, had := realityMLKEM.m[key]
	realityMLKEM.m[key] = need
	realityMLKEM.m[hk] = need
	path := realityMLKEM.cachePath
	var snap map[string]bool
	if path != "" && (!had || prev != need) {
		snap = make(map[string]bool, len(realityMLKEM.m))
		for k, v := range realityMLKEM.m {
			// Persist only hashed keys (32 hex chars, no '|' separator).
			if !strings.Contains(k, "|") {
				snap[k] = v
			}
		}
	}
	realityMLKEM.Unlock()
	if snap != nil {
		go persistRealityMLKEMCache(path, snap)
	}
}

// withRealityMLKEM applies the learned choice; a node not learned yet goes
// without the key share.
func withRealityMLKEM(proxy ProxyConfig) ProxyConfig {
	if key := realityNodeKey(proxy); key != "" {
		proxy.RealityMLKEM, _ = knownRealityMLKEM(key)
	}
	return proxy
}

// probeRealityMLKEM runs try with the learned choice, or without the key share
// for a node not learned yet, and on failure with the other choice. Going from
// "without" to "with" needs the server to have answered: a timeout is what the
// dropped second segment looks like, and a lucky pass with the key share would
// then pin the node to the variant that network breaks.
func probeRealityMLKEM(proxy ProxyConfig, try func(ProxyConfig) (int64, bool, string)) (ProxyConfig, int64, bool, string) {
	key := realityNodeKey(proxy)
	if key == "" {
		ms, ok, reason := try(proxy)
		return proxy, ms, ok, reason
	}
	first, _ := knownRealityMLKEM(key)
	proxy.RealityMLKEM = first
	ms, ok, reason := try(proxy)
	if ok {
		rememberRealityMLKEM(key, first)
		return proxy, ms, true, ""
	}
	if !first && reason == "timeout" {
		return proxy, 0, false, reason
	}
	proxy.RealityMLKEM = !first
	if ms, ok, _ := try(proxy); ok {
		rememberRealityMLKEM(key, !first)
		return proxy, ms, true, ""
	}
	proxy.RealityMLKEM = first
	return proxy, 0, false, reason
}

// LearnRealityMLKEMForConnect settles the choice for a Reality node before its
// session starts. A node already learned is not probed again.
//
// The desktop runs this from Manager.connectOnce; on Android the config build
// is the one place every connect and reload passes through.
func LearnRealityMLKEMForConnect(ctx context.Context, proxy ProxyConfig) ProxyConfig {
	key := realityNodeKey(proxy)
	if key == "" {
		return proxy
	}
	if need, known := knownRealityMLKEM(key); known {
		proxy.RealityMLKEM = need
		return proxy
	}
	ctx, cancel := context.WithTimeout(ctx, realityMLKEMConnectBudget)
	defer cancel()
	learned, _, _, _ := probeRealityMLKEM(proxy, func(p ProxyConfig) (int64, bool, string) {
		return pingThroughNodeProbe(ctx, p, http.MethodGet, config.DefaultPingTestURL)
	})
	return learned
}
