// Copyright (C) 2026 ResultV
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package proxy

import (
	"bytes"
	"fmt"
	"os"
	"sync"

	"github.com/sagernet/sing-box/common/srs"
)

type validatedSRSKey struct {
	size    int64
	modTime int64
}

// srsValidationCache memoises successful validateSRSFile checks by
// (path -> size + modTime). Building one engine config checks the ad-block and
// smart SRS files multiple times (buildDNS, buildRoute, available tags,
// readiness check); inflating and parsing multi-MB binary rule-sets repeatedly
// added ~2 seconds to every connect/reload on mobile CPUs. Any file rewrite
// changes size or mtime and re-validates automatically.
var srsValidationCache struct {
	mu      sync.RWMutex
	entries map[string]validatedSRSKey
}

// validateSRS parses data with sing-box's own rule-set reader — the exact code
// path the engine uses at load time. A nil return therefore guarantees sing-box
// will accept the file. It catches the field failure mode a bare size check
// cannot: a truncated download whose zlib stream fails its checksum on read
// ("restore cached rule-set: read rule[0] zlib invalid checksum"), which
// otherwise bricks rule-set startup.
//
// It lives in its own file rather than beside the ad lists because Smart mode
// validates its rule-sets with it too (smart_ruleset.go), and the no_adblock
// build keeps Smart while dropping the lists.
func validateSRS(data []byte) error {
	if _, err := srs.Read(bytes.NewReader(data), false); err != nil {
		return fmt.Errorf("invalid SRS: %w", err)
	}
	return nil
}

// validateSRSFile reports whether the on-disk SRS at path is at least minBytes
// and passes validateSRS. Valid files are cached by (size, modTime) so repeat
// config builds stat instead of re-inflating the binary trie. Corrupt files
// are removed (best effort) so the caller falls back cleanly.
func validateSRSFile(path string, minBytes int64) bool {
	st, err := os.Stat(path)
	if err != nil || st.Size() < minBytes {
		evictSRSValidationCache(path)
		return false
	}
	key := validatedSRSKey{size: st.Size(), modTime: st.ModTime().UnixNano()}
	srsValidationCache.mu.RLock()
	cached, ok := srsValidationCache.entries[path]
	srsValidationCache.mu.RUnlock()
	if ok && cached == key {
		return true
	}

	data, err := os.ReadFile(path)
	if err != nil {
		evictSRSValidationCache(path)
		return false
	}
	if err := validateSRS(data); err != nil {
		evictSRSValidationCache(path)
		_ = os.Remove(path) // self-heal: drop the corrupt copy
		return false
	}

	srsValidationCache.mu.Lock()
	if srsValidationCache.entries == nil {
		srsValidationCache.entries = make(map[string]validatedSRSKey)
	}
	srsValidationCache.entries[path] = key
	srsValidationCache.mu.Unlock()
	return true
}

func evictSRSValidationCache(path string) {
	srsValidationCache.mu.Lock()
	delete(srsValidationCache.entries, path)
	srsValidationCache.mu.Unlock()
}
