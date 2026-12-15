package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"resultproxy-wails/internal/config"
	"resultproxy-wails/internal/proxy"
	"resultproxy-wails/internal/telegramconnect"
)

type TelegramSubscriptionChoice struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ExpireUnix int64  `json:"expireUnix"`
	Active     bool   `json:"active"`
	Added      bool   `json:"added"`
}

type TelegramConnectResult struct {
	ImportedURL string                       `json:"importedUrl,omitempty"`
	Choices     []TelegramSubscriptionChoice `json:"choices,omitempty"`
}

type TelegramImportResult struct {
	ImportedURL string   `json:"importedUrl,omitempty"`
	FailedIDs   []string `json:"failedIds,omitempty"`
}

var (
	errTelegramConnectBusy  = errors.New("telegram_connect_busy")
	errTelegramImportFailed = errors.New("telegram_import_failed")
)

// ConnectTelegramSubscription completes browser login and imports a single
// subscription, or returns the choices available in the verified account.
func (a *App) ConnectTelegramSubscription(language string) (TelegramConnectResult, error) {
	if a.ctx == nil || a.config == nil {
		return TelegramConnectResult{}, telegramconnect.ErrUnavailable
	}
	a.telegramConnectMu.Lock()
	if a.telegramConnectCancel != nil || a.telegramImporting {
		a.telegramConnectMu.Unlock()
		return TelegramConnectResult{}, errTelegramConnectBusy
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.telegramConnectCancel = cancel
	a.telegramImportChoices = nil
	a.telegramConnectMu.Unlock()
	defer func() {
		cancel()
		a.telegramConnectMu.Lock()
		a.telegramConnectCancel = nil
		a.telegramConnectMu.Unlock()
	}()

	subscriptions, err := telegramconnect.Connect(ctx, telegramconnect.Origin, language, func(loginURL string) {
		wailsRuntime.BrowserOpenURL(a.ctx, loginURL)
	})
	if ctx.Err() != nil {
		return TelegramConnectResult{}, telegramconnect.ErrCancelled
	}
	if err != nil {
		return TelegramConnectResult{}, err
	}

	a.restoreMainWindow()
	if len(subscriptions) == 1 {
		sub := subscriptions[0]
		if !sub.Active {
			return TelegramConnectResult{}, telegramconnect.ErrInactive
		}
		link, err := a.importTelegramSubscription(sub.URL)
		if err != nil {
			return TelegramConnectResult{}, err
		}
		a.finishTelegramImport(hasUsableSubscriptionEntries(a.config.GetConfig().Proxies, link))
		return TelegramConnectResult{ImportedURL: link}, nil
	}

	a.telegramConnectMu.Lock()
	defer a.telegramConnectMu.Unlock()
	if ctx.Err() != nil {
		return TelegramConnectResult{}, telegramconnect.ErrCancelled
	}
	return TelegramConnectResult{Choices: a.setTelegramImportChoices(subscriptions)}, nil
}

func (a *App) setTelegramImportChoices(subscriptions []telegramconnect.AccountSubscription) []TelegramSubscriptionChoice {
	a.telegramImportedUsable = false
	cfg := a.config.GetConfig()
	choices := make([]TelegramSubscriptionChoice, 0, len(subscriptions))
	a.telegramImportChoices = make(map[string]telegramconnect.AccountSubscription, len(subscriptions))
	for _, sub := range subscriptions {
		id := uuid.NewString()
		a.telegramImportChoices[id] = sub
		choices = append(choices, TelegramSubscriptionChoice{
			ID: id, Name: sub.Name, ExpireUnix: sub.ExpireUnix, Active: sub.Active,
			Added: installedTelegramSubscription(cfg, sub.URL) != "",
		})
	}
	return choices
}

// PreviewTelegramSubscription returns the visible server types for a pending
// Telegram choice. Only the import action persists the subscription.
func (a *App) PreviewTelegramSubscription(id string) ([]string, error) {
	a.telegramConnectMu.Lock()
	sub, found := a.telegramImportChoices[id]
	a.telegramConnectMu.Unlock()
	if !found || a.config == nil {
		return nil, errTelegramImportFailed
	}

	var entries []config.ProxyEntry
	cfg := a.config.GetConfig()
	if installed := installedTelegramSubscription(cfg, sub.URL); installed != "" {
		for _, entry := range cfg.Proxies {
			if entry.SubscriptionURL == installed {
				entries = append(entries, entry)
			}
		}
	} else if sub.Active {
		preview, err := a.fetchSubscriptionFromURLWithOptions(sub.URL, false, true)
		if err != nil {
			return nil, errTelegramImportFailed
		}
		entries = preview.Entries
	}

	members := subscriptionAutoMemberIDs(entries)
	types := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !members[entry.ID] {
			types = append(types, entry.Type)
		}
	}
	return types, nil
}

// ImportTelegramSubscriptions installs the selected account subscriptions.
// Failed choices remain available for retry until the selection is closed.
func (a *App) ImportTelegramSubscriptions(ids []string) (TelegramImportResult, error) {
	a.telegramConnectMu.Lock()
	if a.telegramConnectCancel != nil || a.telegramImporting {
		a.telegramConnectMu.Unlock()
		return TelegramImportResult{}, errTelegramConnectBusy
	}
	if len(ids) == 0 || len(ids) > len(a.telegramImportChoices) {
		a.telegramConnectMu.Unlock()
		return TelegramImportResult{}, errTelegramImportFailed
	}
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		sub, found := a.telegramImportChoices[id]
		if !found || !sub.Active || selected[id] {
			a.telegramConnectMu.Unlock()
			return TelegramImportResult{}, errTelegramImportFailed
		}
		selected[id] = true
	}
	a.telegramImporting = true
	choices := a.telegramImportChoices
	usable := a.telegramImportedUsable
	a.telegramConnectMu.Unlock()

	var result TelegramImportResult
	for _, id := range ids {
		sub := choices[id]
		if sub.ExpireUnix > 0 && sub.ExpireUnix <= time.Now().Unix() {
			result.FailedIDs = append(result.FailedIDs, id)
			continue
		}
		link, err := a.importTelegramSubscription(sub.URL)
		if err != nil {
			result.FailedIDs = append(result.FailedIDs, id)
			continue
		}
		if result.ImportedURL == "" {
			result.ImportedURL = link
		}
		usable = usable || hasUsableSubscriptionEntries(a.config.GetConfig().Proxies, link)
	}
	if result.ImportedURL != "" {
		// Pending downloads may still need the temporary Telegram connection.
		a.finishTelegramImport(usable && len(result.FailedIDs) == 0)
	}

	a.telegramConnectMu.Lock()
	a.telegramImportedUsable = usable
	if len(result.FailedIDs) == 0 {
		a.telegramImportChoices = nil
	}
	a.telegramImporting = false
	a.telegramConnectMu.Unlock()
	return result, nil
}

func installedTelegramSubscription(cfg config.AppConfig, link string) string {
	key := telegramconnect.SubscriptionKey(link)
	for _, sub := range cfg.Subscriptions {
		if sub.URL != link && (key == "" || telegramconnect.SubscriptionKey(sub.URL) != key) {
			continue
		}
		if slices.ContainsFunc(cfg.Proxies, func(entry config.ProxyEntry) bool {
			return entry.SubscriptionURL == sub.URL && (entry.Type == "SECTION" || entry.IP != "")
		}) {
			return sub.URL
		}
	}
	return ""
}

func (a *App) importTelegramSubscription(link string) (string, error) {
	if installed := installedTelegramSubscription(a.config.GetConfig(), link); installed != "" {
		return installed, nil
	}
	if _, err := a.addSubscription("ResultV", link, false, "telegram", nil, true); err != nil {
		return "", errTelegramImportFailed
	}
	return link, nil
}

func (a *App) finishTelegramImport(usable bool) {
	if usable {
		a.dropTelegramAccess()
	}
	a.refreshTrayProxyList()
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "config:updated", appConfigForUI(a.config.GetConfig()))
	}
}

// dropTelegramAccess removes the temporary Telegram-only server once the real
// subscription is installed, disconnecting first if the tunnel runs through it.
func (a *App) dropTelegramAccess() {
	cfg := a.config.GetConfig()
	urls := map[string]bool{}
	var ids []string
	for _, sub := range cfg.Subscriptions {
		if telegramconnect.IsAccessSubscription(sub.URL) {
			urls[sub.URL] = true
			ids = append(ids, sub.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	if a.proxy != nil {
		if current := a.proxy.GetStatus().CurrentProxy; current != nil && usesAccessServer(cfg.Proxies, urls, *current) {
			if err := a.Disconnect(); err != nil {
				a.log.Warning(fmt.Sprintf("Не удалось отключить временный сервер Telegram: %v", err))
			}
		}
	}
	for _, id := range ids {
		if err := a.DeleteSubscription(id); err != nil {
			a.log.Warning(fmt.Sprintf("Не удалось удалить временный сервер Telegram: %v", err))
		}
	}
}

func usesAccessServer(entries []config.ProxyEntry, urls map[string]bool, current proxy.ProxyConfig) bool {
	return slices.ContainsFunc(entries, func(entry config.ProxyEntry) bool {
		if !urls[entry.SubscriptionURL] {
			return false
		}
		if current.ID != "" {
			return entry.ID == current.ID
		}
		return entry.IP == current.IP && entry.Port == current.Port
	})
}

// CancelTelegramSubscription cancels the login or discards the pending selection.
func (a *App) CancelTelegramSubscription() {
	a.telegramConnectMu.Lock()
	defer a.telegramConnectMu.Unlock()
	if a.telegramConnectCancel != nil {
		a.telegramConnectCancel()
	}
	if !a.telegramImporting {
		a.telegramImportChoices = nil
		a.telegramImportedUsable = false
	}
}

func hasUsableSubscriptionEntries(entries []config.ProxyEntry, url string) bool {
	return slices.ContainsFunc(entries, func(entry config.ProxyEntry) bool {
		return entry.SubscriptionURL == url && entry.IP != "" && entry.Type != "SECTION"
	})
}
