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
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"resultproxy-wails/internal/config"
)

func TestCascadeWarmConnection(t *testing.T) {
	for _, closeConn := range []bool{false, true} {
		var calls atomic.Int32
		s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "HEAD" {
				t.Errorf("method %s", r.Method)
			}
			if calls.Add(1) == 1 {
				time.Sleep(200 * time.Millisecond)
			}
			if closeConn {
				w.Header().Set("Connection", "close")
			}
			w.WriteHeader(204)
		}))
		ms, ok, _ := warmPing(context.Background(), s.Client().Transport.(*http.Transport), s.URL)
		s.Close()
		if closeConn && (ok || ms != 0) {
			t.Fatal("cold connection accepted")
		}
		if !closeConn && (!ok || calls.Load() != 2 || ms >= 200) {
			t.Fatalf("warm RTT %d ok=%v calls=%d", ms, ok, calls.Load())
		}
	}
}

func TestCascadeRankingAndDisplay(t *testing.T) {
	isolateNodeStats(t)
	ResetAutoSweepCache()
	defer ResetAutoSweepCache()
	old := cascadeProbe
	defer func() { cascadeProbe = old }()
	var calls atomic.Int32
	cascadeProbe = func(ctx context.Context, p ProxyConfig, bind string) (int64, bool, string) {
		calls.Add(1)
		if p.Port == 1 {
			return 0, false, "timeout"
		}
		return int64(110 - p.Port), true, ""
	}
	var members []config.ProxyEntry
	for i := 1; i <= 6; i++ {
		members = append(members, config.ProxyEntry{Type: "VLESS", IP: "127.0.0.1", Port: i, AutoGroup: "⚡ Авто | Каскад"})
	}
	ranked, d := RankAutoCandidates(context.Background(), members, "")
	if len(ranked) != 5 || ranked[0].Port != 6 || calls.Load() != 6 || d.Phase2[0].Stage != cascadeStage {
		t.Fatalf("ranked=%v probes=%d", ranked, calls.Load())
	}
	p := members[5]
	p.AutoGroup = ""
	if PingConfigFromEntry(p).cascadePing {
		t.Fatal("ordinary node misclassified")
	}
	p.Type = "HYSTERIA2"
	p.Name = "Германия | Каскад Hysteria2"
	m := &Manager{}
	r := m.Ping(p.IP, p.Port, p.Type, PingConfigFromEntry(p), PingOptions{Type: config.PingTypeAuto})
	if !r.Reachable || r.LatencyMs != 104 || r.CheckType != cascadeStage {
		t.Fatal(r)
	}
	p.Port = 1
	r = m.Ping(p.IP, p.Port, p.Type, PingConfigFromEntry(p), PingOptions{Type: config.PingTypeAuto})
	if r.Reachable || r.Reason != "timeout" {
		t.Fatal(r)
	}
}

func TestCascadePriorityBypassesFullPingEngineSem(t *testing.T) {
	old := cascadeProbe
	defer func() { cascadeProbe = old }()
	cascadeProbe = func(ctx context.Context, p ProxyConfig, bind string) (int64, bool, string) {
		return 42, true, ""
	}

	// Забиваем все слоты pingEngineSem, имитируя фоновый пинг списка серверов при старте.
	for i := 0; i < pingEngineMaxConcurrency; i++ {
		pingEngineSem <- struct{}{}
	}
	defer func() {
		for i := 0; i < pingEngineMaxConcurrency; i++ {
			<-pingEngineSem
		}
	}()

	p := config.ProxyEntry{Type: "HYSTERIA2", IP: "127.0.0.1", Port: 443, Name: "🇵🇱 Польша | Каскад Hysteria2"}
	m := &Manager{}

	done := make(chan PingResultDTO, 1)
	go func() {
		done <- m.Ping(p.IP, p.Port, p.Type, PingConfigFromEntry(p), PingOptions{
			Type:     config.PingTypeAuto,
			Timeout:  2 * time.Second,
			Priority: true,
		})
	}()

	select {
	case r := <-done:
		if !r.Reachable || r.LatencyMs != 42 {
			t.Fatalf("ожидали 42ms/reachable, получили %+v", r)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("приоритетный каскадный пинг при подключении застрял в очереди pingEngineSem")
	}
}
