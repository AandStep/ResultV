package mobile

import (
	"testing"
)

type telegramBrowserFunc func(string)

func (f telegramBrowserFunc) OpenLoginURL(url string) { f(url) }

func TestTelegramLoginCanCancelBeforeOpeningBrowser(t *testing.T) {
	login := NewTelegramLogin()
	login.Cancel()
	_, err := login.Connect("en", telegramBrowserFunc(func(string) {
		t.Error("a cancelled login opened the browser")
	}))
	if err == nil || err.Error() != "telegram_cancelled" {
		t.Fatalf("cancelled login returned %v", err)
	}
}
