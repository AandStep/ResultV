package mobile

import (
	"context"
	"encoding/json"

	"resultproxy-wails/internal/telegramconnect"
)

// TelegramBrowser opens the verified service URL in Android's browser.
type TelegramBrowser interface {
	OpenLoginURL(url string)
}

// TelegramLogin is a single browser login attempt. Cancel can interrupt Connect.
type TelegramLogin struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func NewTelegramLogin() *TelegramLogin {
	ctx, cancel := context.WithCancel(context.Background())
	return &TelegramLogin{ctx: ctx, cancel: cancel}
}

func (l *TelegramLogin) Cancel() { l.cancel() }

// Connect blocks until the browser returns or the login is cancelled.
func (l *TelegramLogin) Connect(language string, browser TelegramBrowser) (string, error) {
	defer l.cancel()
	if l.ctx.Err() != nil {
		return "", telegramconnect.ErrCancelled
	}
	subs, err := telegramconnect.Connect(l.ctx, telegramconnect.Origin, language, browser.OpenLoginURL)
	if l.ctx.Err() != nil {
		return "", telegramconnect.ErrCancelled
	}
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(subs)
	return string(data), err
}

func TelegramSubscriptionKey(url string) string { return telegramconnect.SubscriptionKey(url) }

func IsTelegramAccessSubscription(url string) bool { return telegramconnect.IsAccessSubscription(url) }
