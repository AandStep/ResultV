package mitm

import (
	"slices"
	"testing"
)

func TestDefaultMITMExceptionsIncludesMessagingAndMetaDomains(t *testing.T) {
	exceptions := defaultMITMExceptions()
	required := []string{
		"whatsapp.com",
		"whatsapp.net",
		"fbcdn.net",
		"facebook.com",
		"instagram.com",
		"cdninstagram.com",
		"telegram.org",
		"t.me",
	}
	for _, domain := range required {
		if !slices.Contains(exceptions, domain) {
			t.Errorf("defaultMITMExceptions() missing %q", domain)
		}
	}
}
