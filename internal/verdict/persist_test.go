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

package verdict

import (
	"bytes"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadPreviousVersionForgetsLearnedDirect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "verdicts.json")
	s, err := Load(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Learn("broken.example", Direct)
	s.Learn("blocked.example", Proxy)
	s.Seed("manual.example", Direct, SourceUser)
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(data, []byte(`"version":6`), []byte(`"version":4`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := Load(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := restored.Lookup("broken.example"); ok {
		t.Fatal("retained former learned Direct")
	}
	for host, want := range map[string]Decision{"blocked.example": Proxy, "manual.example": Direct} {
		if rec, ok := restored.Lookup(host); !ok || rec.Decision != want {
			t.Errorf("%s: got %+v, want %v", host, rec, want)
		}
	}
}

func TestEgressScopingAndProbeScope(t *testing.T) {
	s := New([]byte("salt"), nil)
	s.SetEgress("node-a")
	scopeA := s.ProbeScope()
	if !s.LearnInScope(scopeA, "site.example", Proxy) {
		t.Fatal("LearnInScope failed for active scope")
	}
	if rec, ok := s.Lookup("site.example"); !ok || rec.Decision != Proxy {
		t.Fatalf("lookup on node-a: %+v, ok=%v", rec, ok)
	}

	s.SetEgress("node-b")
	if scopeA.Err() == nil {
		t.Fatal("SetEgress did not cancel previous ProbeScope")
	}
	if _, ok := s.Lookup("site.example"); ok {
		t.Fatal("learned verdict leaked across egress")
	}
	if s.LearnInScope(scopeA, "stale.example", Direct) {
		t.Fatal("LearnInScope wrote with stale scope")
	}

	s.SetEgress("node-a")
	if rec, ok := s.Lookup("site.example"); !ok || rec.Decision != Proxy {
		t.Fatalf("verdict did not return for node-a: %+v, ok=%v", rec, ok)
	}
}

func TestInvalidateDirectInScopeAndForgetParent(t *testing.T) {
	s := New([]byte("salt"), nil)
	scope := s.ProbeScope()
	s.LearnInScope(scope, "ok.example", Direct)
	rec, ok := s.Lookup("ok.example")
	if !ok || rec.Decision != Direct {
		t.Fatalf("expected learned Direct, got %+v (%v)", rec, ok)
	}
	s.InvalidateDirectInScope(scope, "ok.example", netip.Addr{}, rec)
	if _, ok := s.Lookup("ok.example"); ok {
		t.Fatal("InvalidateDirectInScope did not clear Direct")
	}

	s.Learn("parent.example", Proxy)
	s.ForgetLearned("child.parent.example")
	if _, ok := s.Lookup("child.parent.example"); ok {
		t.Fatal("ForgetLearned left covering learned parent Proxy in place")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	now := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	path := filepath.Join(t.TempDir(), "verdicts.cache.json")

	s, err := Load(path, clock)
	if err != nil {
		t.Fatalf("Load on a missing file must succeed: %v", err)
	}
	s.SetNamespace("home")
	s.Learn("kept.example", Proxy)
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}

	back, err := Load(path, clock)
	if err != nil {
		t.Fatal(err)
	}
	back.SetNamespace("home")
	rec, ok := back.Lookup("kept.example")
	if !ok || rec.Decision != Proxy {
		t.Fatalf("round trip lost the verdict: %v, ok=%v", rec.Decision, ok)
	}
}

// The file is the one artefact a VPN must not turn into a browsing history.
func TestFileHoldsNoPlaintextNames(t *testing.T) {
	now := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	path := filepath.Join(t.TempDir(), "verdicts.cache.json")

	s, _ := Load(path, clock)
	s.SetNamespace("home")
	s.Learn("very-private-site.example", Proxy)
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "very-private-site") {
		t.Fatal("a visited domain was written to disk in the clear")
	}
}

func TestSaveDropsExpiredRecords(t *testing.T) {
	now := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	path := filepath.Join(t.TempDir(), "verdicts.cache.json")

	s, _ := Load(path, clock)
	s.SetNamespace("home")
	s.Learn("gone.example", Direct)
	s.Learn("stays.example", Proxy)

	now = now.Add(TTLDirect + time.Hour)
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}

	back, _ := Load(path, clock)
	back.SetNamespace("home")
	if _, ok := back.Lookup("stays.example"); !ok {
		t.Error("a live verdict was pruned")
	}
	if len(back.spaces["home"]) != 1 {
		t.Errorf("expired record survived the save: %d entries", len(back.spaces["home"]))
	}
}

func TestLoadOfCorruptFileStartsClean(t *testing.T) {
	path := filepath.Join(t.TempDir(), "verdicts.cache.json")
	if err := os.WriteFile(path, []byte("{ this is not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path, nil)
	if err != nil {
		t.Fatalf("a corrupt cache must not be fatal: %v", err)
	}
	if s == nil || len(s.salt) == 0 {
		t.Fatal("Load must hand back a usable store with a fresh salt")
	}
}

func TestSaltSurvivesReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "verdicts.cache.json")
	s, _ := Load(path, nil)
	first := string(s.salt)
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	back, _ := Load(path, nil)
	if string(back.salt) != first {
		t.Fatal("a new salt on every start would invalidate every stored key")
	}
}
