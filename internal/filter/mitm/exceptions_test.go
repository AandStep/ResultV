package mitm

import (
	"slices"
	"testing"
)

func TestDefaultMITMExceptionsIncludesMessagingAndMetaDomains(t *testing.T) {
	exceptions := defaultMITMExceptions()
	required := []string{
		"ggpht.com",
		"googleusercontent.com",
		"whatsapp.com",
		"whatsapp.net",
		"fbcdn.net",
		"facebook.com",
		"instagram.com",
		"cdninstagram.com",
		"telegram.org",
		"t.me",
		"tbank.ru",
		"alfabank.ru",
		"nalog.gov.ru",
		"mos.ru",
		"nspk.ru",
		"mironline.ru",
	}
	for _, domain := range required {
		if !slices.Contains(exceptions, domain) {
			t.Errorf("defaultMITMExceptions() missing %q", domain)
		}
	}
}
