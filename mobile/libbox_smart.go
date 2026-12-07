// SPDX-License-Identifier: GPL-3.0-or-later
// Proprietary license and copyright notice at https://vpncore.org/legal

package mobile

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
)

var (
	smartRelayMu     sync.Mutex
	smartRelay       *proxy.SmartRelay
	smartRelayEgress string
)

// StartAdaptiveSmart поднимает реле адаптивного Smart на loopback.
//
// Зовётся ПЕРЕД стартом движка и на том же флаге, на котором собран конфиг:
// аутбаунд smart-relay, за которым никто не слушает, проглотит весь трафик,
// не покрытый другими правилами.
//
// Повторный вызов ничего не делает: Kotlin зовёт это на каждом подключении, а
// перезагрузка конфига не повод терять выученное этой сессией.
//
// Возвращает JSON {"started":true,"port":<порт>} — тот же контракт
// «JSON или ошибка», что у остальных биндингов этого файла.
func StartAdaptiveSmart(dataDir string, memoryOnly bool) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("dataDir is required")
	}
	smartRelayMu.Lock()
	defer smartRelayMu.Unlock()
	if smartRelay != nil {
		return fmt.Sprintf(`{"started":true,"port":%d}`, smartRelay.Port()), nil
	}
	relay, err := proxy.StartSmartRelay(proxy.SmartRelayOptions{
		DataDir:        dataDir,
		ListenPort:     SmartRelayPort,
		TunnelPort:     SmartRaceInboundPort,
		ExitTunnelPort: smartRaceExitInboundPort,
		MemoryOnly:     memoryOnly,
		EgressKey:      smartRelayEgress,
	})
	if err != nil {
		return "", err
	}
	smartRelay = relay
	return fmt.Sprintf(`{"started":true,"port":%d}`, relay.Port()), nil
}

// StopAdaptiveSmart гасит реле и сохраняет выученное. Безопасно звать, когда
// оно не поднято.
func StopAdaptiveSmart() {
	smartRelayMu.Lock()
	defer smartRelayMu.Unlock()
	if smartRelay != nil {
		_ = smartRelay.Close()
		smartRelay = nil
	}
}

// SetAdaptiveSmartEgress scopes learned verdicts to the active VPN route.
func SetAdaptiveSmartEgress(egress string) {
	setActiveSmartEgress(egress)
}

func setActiveSmartEgress(egress string) {
	smartRelayMu.Lock()
	defer smartRelayMu.Unlock()
	smartRelayEgress = egress
	if smartRelay != nil {
		smartRelay.SetEgress(egress)
	}
}

func smartEgressKey(entry config.ProxyEntry, exit *config.Socks5ExitConfig) string {
	key := fmt.Sprintf("%s|%s:%d", strings.ToUpper(strings.TrimSpace(entry.Type)), strings.ToLower(strings.TrimSpace(entry.IP)), entry.Port)
	if exit != nil && exit.Enabled && strings.TrimSpace(exit.Host) != "" && exit.Port > 0 {
		key += fmt.Sprintf("|socks5:%s:%d", strings.ToLower(strings.TrimSpace(exit.Host)), exit.Port)
	}
	return key
}

// AdaptiveSmartRunning — поднято ли реле. Нужно Kotlin для строки в логе и
// тестам, чтобы не гадать по порту.
func AdaptiveSmartRunning() bool {
	smartRelayMu.Lock()
	defer smartRelayMu.Unlock()
	return smartRelay != nil
}

// GetAdaptiveSmartLearnedRoutes returns {items, hidden} for Android settings.
func GetAdaptiveSmartLearnedRoutes(dataDir string) (string, error) {
	return adaptiveSmartLearnedRoutes(dataDir, "", false)
}

// ForgetAdaptiveSmartLearnedRoute removes one learned destination.
func ForgetAdaptiveSmartLearnedRoute(dataDir, host string) (string, error) {
	return adaptiveSmartLearnedRoutes(dataDir, host, false)
}

// ClearAdaptiveSmartLearnedRoutes resets all learned decisions.
func ClearAdaptiveSmartLearnedRoutes(dataDir string) (string, error) {
	return adaptiveSmartLearnedRoutes(dataDir, "", true)
}

func adaptiveSmartLearnedRoutes(dataDir, host string, reset bool) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", fmt.Errorf("dataDir is required")
	}
	smartRelayMu.Lock()
	defer smartRelayMu.Unlock()
	routes, err := proxy.ManageSmartLearnedRoutes(dataDir, smartRelay, host, reset)
	if err != nil {
		return "", err
	}
	result, err := json.Marshal(routes)
	return string(result), err
}
