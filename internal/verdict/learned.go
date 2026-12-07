// SPDX-License-Identifier: GPL-3.0-or-later
// Proprietary license and copyright notice at https://vpncore.org/legal

package verdict

// Learned returns confirmed named decisions and a count of the remaining
// confirmed live decisions, which only exist as hashes after a restart.
func (s *Store) Learned(decision Decision) (map[string]Record, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make(map[string]Record)
	hidden := 0
	now := s.now()
	for hash, rec := range s.spaces[s.ns] {
		if rec.Source != SourceLearned || rec.Decision != decision || rec.Unverified ||
			!s.matchesEgress(rec) ||
			(!rec.ExpiresAt.IsZero() && !rec.ExpiresAt.After(now)) {
			continue
		}
		if name, ok := s.plain[hash]; ok {
			items[name] = rec
		} else {
			hidden++
		}
	}
	return items, hidden
}

// ForgetLearned removes a learned destination and its promotion vote in the
// active network. Explicit and built-in routes remain in effect.
func (s *Store) ForgetLearned(host string) {
	key := NormalizeHost(host)
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidateProbesLocked()
	hash := s.hash(key)
	if rec, ok := s.spaces[s.ns][hash]; ok && rec.Source == SourceLearned {
		delete(s.spaces[s.ns], hash)
	}
	if parent := promotionParent(key); parent != "" {
		delete(s.children[s.ns][s.hash(parent)], hash)
	}
	// A learned parent that still covers this name would make the explicit
	// deletion ineffective. Keep seeded rules and independently learned siblings.
	for _, parent := range Suffixes(key)[1:] {
		parentHash := s.hash(parent)
		if rec, ok := s.spaces[s.ns][parentHash]; ok && rec.Source == SourceLearned && rec.Decision == Proxy {
			delete(s.spaces[s.ns], parentHash)
			delete(s.children[s.ns], parentHash)
		}
	}
}

// ClearLearned removes learned decisions across networks, including hashed
// destinations from previous sessions.
func (s *Store) ClearLearned() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidateProbesLocked()
	for _, space := range s.spaces {
		for hash, rec := range space {
			if rec.Source == SourceLearned {
				delete(space, hash)
			}
		}
	}
	clear(s.children)
}
