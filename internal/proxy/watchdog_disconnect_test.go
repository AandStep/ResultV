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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"resultproxy-wails/internal/logger"
)

type disconnectRaceEngine struct {
	stubEngine
	stopOnce      sync.Once
	engineStopped chan struct{}
}

func (e *disconnectRaceEngine) Stop() error {
	_ = e.stubEngine.Stop()
	e.stopOnce.Do(func() {
		close(e.engineStopped)
	})
	return nil
}

type slowDisableSystemProxy struct {
	stubSystemProxy
	delay time.Duration
}

func (s *slowDisableSystemProxy) Disable() error {
	time.Sleep(s.delay)
	return s.stubSystemProxy.Disable()
}

// TestDisconnect_StopsWatchdogBeforeEngineStop ensures that stopping the engine
// during Disconnect() never races with an in-flight (or newly ticked) health
// probe and logs "[KILL SWITCH] Проба не прошла (1/2): connection_refused".
func TestDisconnect_StopsWatchdogBeforeEngineStop(t *testing.T) {
	oldInterval := watchdogTunnelInterval
	oldProbe := probeProxyHealthProbe
	watchdogTunnelInterval = 5 * time.Millisecond
	t.Cleanup(func() {
		watchdogTunnelInterval = oldInterval
		probeProxyHealthProbe = oldProbe
	})

	eng := &disconnectRaceEngine{
		stubEngine:    stubEngine{running: true},
		engineStopped: make(chan struct{}),
	}

	probeStarted := make(chan struct{})
	probeDone := make(chan struct{})
	var probeOnce sync.Once
	var probeCount atomic.Int32

	probeProxyHealthProbe = func(_ int) (bool, string) {
		n := probeCount.Add(1)
		if n == 1 {
			probeOnce.Do(func() { close(probeStarted) })
			<-eng.engineStopped
			defer close(probeDone)
			return false, "connection_refused"
		}
		return false, "connection_refused"
	}

	m := NewManager(logger.New())
	m.engine = eng
	m.sysProxy = &slowDisableSystemProxy{delay: 50 * time.Millisecond}

	m.mu.Lock()
	m.connected = true
	m.killSwitch = true
	m.localPort = 14081
	m.mode = ProxyModeTunnel
	m.startHealthWatchdogLocked(ProxyConfig{IP: "1.2.3.4", Port: 443, Type: "vless"}, ProxyModeTunnel)
	m.mu.Unlock()

	select {
	case <-probeStarted:
	case <-time.After(time.Second):
		t.Fatal("watchdog probe did not start in time")
	}

	if err := m.Disconnect(); err != nil {
		t.Fatalf("Disconnect() error = %v", err)
	}

	select {
	case <-probeDone:
	case <-time.After(time.Second):
		t.Fatal("in-flight probe did not return after engine stop")
	}
	// Let the watchdog goroutine acquire m.mu and observe the bumped healthGen.
	time.Sleep(20 * time.Millisecond)

	for _, entry := range m.log.GetAll() {
		if strings.Contains(entry.Msg, "Проба не прошла") || strings.Contains(entry.Msg, "[KILL SWITCH]") {
			t.Fatalf("unexpected watchdog/kill-switch log during Disconnect: %+v", entry)
		}
	}
}
