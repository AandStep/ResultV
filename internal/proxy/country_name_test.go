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

import "testing"

func TestCountryFromDisplayName(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		// Exact cases from user report (RU relay + Hysteria2 without flag emojis)
		{"Нидерланды (Hysteria)", "nl"},
		{"Германия (Hysteria)", "de"},
		{"Финляндия (Hysteria)", "fi"},
		{"Швеция (Hysteria)", "se"},
		{"Австрия (Hysteria)", "at"},
		{"США (Hysteria)", "us"},
		{"Япония (Hysteria)", "jp"},

		// Punctuation, numbers, multi-word, case, ё/diacritics
		{"Польша-1", "pl"},
		{"Нидерланды1", "nl"},
		{"Germany01 | VLESS", "de"},
		{"United States - New York", "us"},
		{"United States of America", "us"},
		{"Соединённые Штаты", "us"},
		{"United Kingdom (London)", "gb"},
		{"UK Fast", "gb"},
		{"South Korea #2", "kr"},
		{"North Korea", "kp"},
		{"Hong Kong 01", "hk"},
		{"New Zealand", "nz"},
		{"Türkiye Istanbul", "tr"},
		{"Объединённые Арабские Эмираты", "ae"},
		{"ОАЭ Дубай", "ae"},
		{"Тайланд (Бангкок)", "th"},
		{"Голландия #3", "nl"},
		{"Россия-1", "ru"},
		{"Russia Moscow", "ru"},

		// Relay / target-audience phrasing must not pick the source country
		{"Для России — Германия", "de"},
		{"Для РФ — Нидерланды", "nl"},
		{"Нидерланды (через РФ)", "nl"},
		{"Via Russia - Finland", "fi"},
		{"For Russia | Fast", ""},
		{"Обход белых списков РФ", ""},
		{"Через Россию", ""},

		// Must not match substrings or non-country VPN terms
		{"Hysteria2", ""},
		{"VLESS Reality Auto", ""},
		{"Main Server #1", ""},
		{"impVPN Auto", ""},
		{"Белые списки", ""},
		{"Канал связи", ""},
		{"No. 1 Germany", "de"},
		{"192.0.2.1:443", ""},
		{"", ""},
	}

	for _, tc := range cases {
		if got := countryFromDisplayName(tc.name); got != tc.want {
			t.Errorf("countryFromDisplayName(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCountryFromNameAndHostPriority(t *testing.T) {
	// Leading flag emoji still beats country name and hostname.
	if got := countryFromNameAndHost("🇩🇪 Нидерланды", "ru1.example.com"); got != "de" {
		t.Fatalf("flag emoji priority: got %q, want de", got)
	}
	// Country name beats RU relay hostname hint.
	if got := countryFromNameAndHost("Нидерланды (Hysteria)", "ru1.example.com"); got != "nl" {
		t.Fatalf("country name over hostname: got %q, want nl", got)
	}
	// Hostname hint still works when name has neither flag nor country name.
	if got := countryFromNameAndHost("Fast Hysteria", "fi2.example.com"); got != "fi" {
		t.Fatalf("hostname fallback: got %q, want fi", got)
	}
}
