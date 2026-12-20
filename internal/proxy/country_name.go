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
	"unicode"
	"unicode/utf8"
)

const riMin, riMax = '\U0001F1E6', '\U0001F1FF'

func countryFromLeadingFlagEmoji(displayName string) string {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		return ""
	}
	r, w := utf8.DecodeRuneInString(displayName)
	if r == utf8.RuneError || w == 0 {
		return ""
	}
	r2, w2 := utf8.DecodeRuneInString(displayName[w:])
	if r2 == utf8.RuneError || w2 == 0 {
		return ""
	}
	if r >= riMin && r <= riMax && r2 >= riMin && r2 <= riMax {
		c1 := byte(r - riMin + 'a')
		c2 := byte(r2 - riMin + 'a')
		if c1 >= 'a' && c1 <= 'z' && c2 >= 'a' && c2 <= 'z' {
			return string([]byte{c1, c2})
		}
	}
	return ""
}

func countryHintFromHostname(hostname string) string {
	hostname = strings.ToLower(strings.TrimSpace(hostname))
	if hostname == "" || strings.HasPrefix(hostname, "[") {
		return ""
	}
	dot := strings.IndexByte(hostname, '.')
	if dot <= 0 {
		return ""
	}
	first := hostname[:dot]
	if len(first) == 2 && first[0] >= 'a' && first[0] <= 'z' && first[1] >= 'a' && first[1] <= 'z' {
		return first
	}
	if len(first) >= 3 && first[0] >= 'a' && first[0] <= 'z' && first[1] >= 'a' && first[1] <= 'z' {
		suffix := first[2:]
		allNum := true
		for i := 0; i < len(suffix); i++ {
			if suffix[i] < '0' || suffix[i] > '9' {
				allNum = false
				break
			}
		}
		if allNum {
			return first[:2]
		}
	}
	return ""
}

// CountryFromDisplayName infers a two-letter country/region code from a display
// name (leading flag emoji first, then country name tokens). Returns "" when no
// country is indicated.
func CountryFromDisplayName(displayName string) string {
	if c := countryFromLeadingFlagEmoji(displayName); c != "" {
		return c
	}
	return countryFromDisplayName(displayName)
}

func countryFromNameAndHost(displayName, hostname string) string {
	if c := CountryFromDisplayName(displayName); c != "" {
		return c
	}
	return countryHintFromHostname(hostname)
}

// Keep this table and matching rules in sync with frontend/src/utils/countryName.js.
const maxCountryNameWords = 4

// Prepositions/negations that indicate the following country describes the user
// or relay hop ("Для России — Германия", "Via Russia - Netherlands") rather
// than the server's exit country.
var countryNameSkipBefore = map[string]struct{}{
	"для":     {},
	"через":   {},
	"из":      {},
	"без":     {},
	"не":      {},
	"for":     {},
	"via":     {},
	"through": {},
	"from":    {},
	"without": {},
	"not":     {},
}

var countryNameToISO = map[string]string{
	// Europe
	"нидерланды":             "nl",
	"голландия":              "nl",
	"netherlands":            "nl",
	"holland":                "nl",
	"германия":               "de",
	"фрг":                    "de",
	"germany":                "de",
	"финляндия":              "fi",
	"finland":                "fi",
	"швеция":                 "se",
	"sweden":                 "se",
	"австрия":                "at",
	"austria":                "at",
	"великобритания":         "gb",
	"британия":               "gb",
	"англия":                 "gb",
	"шотландия":              "gb",
	"united kingdom":         "gb",
	"great britain":          "gb",
	"britain":                "gb",
	"england":                "gb",
	"scotland":               "gb",
	"uk":                     "gb",
	"франция":                "fr",
	"france":                 "fr",
	"польша":                 "pl",
	"poland":                 "pl",
	"швейцария":              "ch",
	"switzerland":            "ch",
	"италия":                 "it",
	"italy":                  "it",
	"испания":                "es",
	"spain":                  "es",
	"португалия":             "pt",
	"portugal":               "pt",
	"бельгия":                "be",
	"belgium":                "be",
	"люксембург":             "lu",
	"luxembourg":             "lu",
	"ирландия":               "ie",
	"ireland":                "ie",
	"исландия":               "is",
	"iceland":                "is",
	"норвегия":               "no",
	"norway":                 "no",
	"дания":                  "dk",
	"denmark":                "dk",
	"чехия":                  "cz",
	"czech":                  "cz",
	"czechia":                "cz",
	"czech republic":         "cz",
	"словакия":               "sk",
	"slovakia":               "sk",
	"словения":               "si",
	"slovenia":               "si",
	"венгрия":                "hu",
	"hungary":                "hu",
	"румыния":                "ro",
	"romania":                "ro",
	"болгария":               "bg",
	"bulgaria":               "bg",
	"греция":                 "gr",
	"greece":                 "gr",
	"кипр":                   "cy",
	"cyprus":                 "cy",
	"мальта":                 "mt",
	"malta":                  "mt",
	"хорватия":               "hr",
	"croatia":                "hr",
	"сербия":                 "rs",
	"serbia":                 "rs",
	"черногория":             "me",
	"montenegro":             "me",
	"босния":                 "ba",
	"босния и герцеговина":   "ba",
	"bosnia":                 "ba",
	"bosnia and herzegovina": "ba",
	"албания":                "al",
	"albania":                "al",
	"македония":              "mk",
	"северная македония":     "mk",
	"macedonia":              "mk",
	"north macedonia":        "mk",
	"молдова":                "md",
	"молдавия":               "md",
	"moldova":                "md",
	"украина":                "ua",
	"ukraine":                "ua",
	"беларусь":               "by",
	"белоруссия":             "by",
	"belarus":                "by",
	"россия":                 "ru",
	"российская федерация": "ru",
	"russia":             "ru",
	"russian federation": "ru",
	"эстония":            "ee",
	"estonia":            "ee",
	"латвия":             "lv",
	"latvia":             "lv",
	"литва":              "lt",
	"lithuania":          "lt",
	"андорра":            "ad",
	"andorra":            "ad",
	"монако":             "mc",
	"monaco":             "mc",
	"лихтенштейн":        "li",
	"liechtenstein":      "li",
	"сан марино":         "sm",
	"san marino":         "sm",
	"ватикан":            "va",
	"vatican":            "va",
	"vatican city":       "va",
	"гибралтар":          "gi",
	"gibraltar":          "gi",
	"фареры":             "fo",
	"фарерские острова":  "fo",
	"faroe islands":      "fo",
	"гренландия":         "gl",
	"greenland":          "gl",

	// Caucasus & Central Asia
	"турция":       "tr",
	"turkey":       "tr",
	"turkiye":      "tr",
	"казахстан":    "kz",
	"kazakhstan":   "kz",
	"узбекистан":   "uz",
	"uzbekistan":   "uz",
	"кыргызстан":   "kg",
	"киргизия":     "kg",
	"kyrgyzstan":   "kg",
	"таджикистан":  "tj",
	"tajikistan":   "tj",
	"туркменистан": "tm",
	"туркмения":    "tm",
	"turkmenistan": "tm",
	"армения":      "am",
	"armenia":      "am",
	"грузия":       "ge",
	"georgia":      "ge",
	"азербайджан":  "az",
	"azerbaijan":   "az",
	"монголия":     "mn",
	"mongolia":     "mn",

	// Americas
	"сша":               "us",
	"соединенные штаты": "us",
	"соединенные штаты америки": "us",
	"united states":            "us",
	"united states of america": "us",
	"usa":                      "us",
	"канада":                   "ca",
	"canada":                   "ca",
	"мексика":                  "mx",
	"mexico":                   "mx",
	"бразилия":                 "br",
	"brazil":                   "br",
	"аргентина":                "ar",
	"argentina":                "ar",
	"чили":                     "cl",
	"chile":                    "cl",
	"колумбия":                 "co",
	"colombia":                 "co",
	"перу":                     "pe",
	"peru":                     "pe",
	"уругвай":                  "uy",
	"uruguay":                  "uy",
	"парагвай":                 "py",
	"paraguay":                 "py",
	"боливия":                  "bo",
	"bolivia":                  "bo",
	"эквадор":                  "ec",
	"ecuador":                  "ec",
	"венесуэла":                "ve",
	"venezuela":                "ve",
	"коста рика":               "cr",
	"costa rica":               "cr",
	"панама":                   "pa",
	"panama":                   "pa",
	"пуэрто рико":              "pr",
	"puerto rico":              "pr",
	"куба":                     "cu",
	"cuba":                     "cu",
	"доминикана":               "do",
	"доминиканская республика": "do",
	"dominican republic":       "do",
	"ямайка":                   "jm",
	"jamaica":                  "jm",
	"гватемала":                "gt",
	"guatemala":                "gt",
	"гондурас":                 "hn",
	"honduras":                 "hn",
	"сальвадор":                "sv",
	"el salvador":              "sv",
	"никарагуа":                "ni",
	"nicaragua":                "ni",
	"белиз":                    "bz",
	"belize":                   "bz",
	"багамы":                   "bs",
	"bahamas":                  "bs",
	"барбадос":                 "bb",
	"barbados":                 "bb",
	"гаити":                    "ht",
	"haiti":                    "ht",
	"тринидад и тобаго":        "tt",
	"trinidad and tobago":      "tt",

	// Asia-Pacific
	"япония":            "jp",
	"japan":             "jp",
	"сингапур":          "sg",
	"singapore":         "sg",
	"гонконг":           "hk",
	"hong kong":         "hk",
	"hongkong":          "hk",
	"тайвань":           "tw",
	"taiwan":            "tw",
	"макао":             "mo",
	"macau":             "mo",
	"macao":             "mo",
	"китай":             "cn",
	"кнр":               "cn",
	"china":             "cn",
	"южная корея":       "kr",
	"корея":             "kr",
	"south korea":       "kr",
	"republic of korea": "kr",
	"korea":             "kr",
	"северная корея":    "kp",
	"кндр":              "kp",
	"north korea":       "kp",
	"индия":             "in",
	"india":             "in",
	"таиланд":           "th",
	"тайланд":           "th",
	"thailand":          "th",
	"вьетнам":           "vn",
	"vietnam":           "vn",
	"индонезия":         "id",
	"indonesia":         "id",
	"малайзия":          "my",
	"malaysia":          "my",
	"филиппины":         "ph",
	"philippines":       "ph",
	"пакистан":          "pk",
	"pakistan":          "pk",
	"бангладеш":         "bd",
	"bangladesh":        "bd",
	"шри ланка":         "lk",
	"sri lanka":         "lk",
	"непал":             "np",
	"nepal":             "np",
	"камбоджа":          "kh",
	"cambodia":          "kh",
	"лаос":              "la",
	"laos":              "la",
	"мьянма":            "mm",
	"myanmar":           "mm",
	"бруней":            "bn",
	"brunei":            "bn",
	"австралия":         "au",
	"australia":         "au",
	"новая зеландия":    "nz",
	"new zealand":       "nz",
	"фиджи":             "fj",
	"fiji":              "fj",

	// Middle East
	"израиль": "il",
	"israel":  "il",
	"оаэ":     "ae",
	"эмираты": "ae",
	"объединенные арабские эмираты": "ae",
	"united arab emirates": "ae",
	"uae":                  "ae",
	"саудовская аравия":    "sa",
	"saudi arabia":         "sa",
	"катар":                "qa",
	"qatar":                "qa",
	"бахрейн":              "bh",
	"bahrain":              "bh",
	"кувейт":               "kw",
	"kuwait":               "kw",
	"оман":                 "om",
	"oman":                 "om",
	"иордания":             "jo",
	"jordan":               "jo",
	"ливан":                "lb",
	"lebanon":              "lb",
	"иран":                 "ir",
	"iran":                 "ir",
	"ирак":                 "iq",
	"iraq":                 "iq",
	"сирия":                "sy",
	"syria":                "sy",
	"йемен":                "ye",
	"yemen":                "ye",
	"афганистан":           "af",
	"afghanistan":          "af",
	"палестина":            "ps",
	"palestine":            "ps",

	// Africa
	"египет":        "eg",
	"egypt":         "eg",
	"юар":           "za",
	"южная африка":  "za",
	"south africa":  "za",
	"марокко":       "ma",
	"morocco":       "ma",
	"алжир":         "dz",
	"algeria":       "dz",
	"тунис":         "tn",
	"tunisia":       "tn",
	"ливия":         "ly",
	"libya":         "ly",
	"нигерия":       "ng",
	"nigeria":       "ng",
	"кения":         "ke",
	"kenya":         "ke",
	"гана":          "gh",
	"ghana":         "gh",
	"эфиопия":       "et",
	"ethiopia":      "et",
	"танзания":      "tz",
	"tanzania":      "tz",
	"уганда":        "ug",
	"uganda":        "ug",
	"сенегал":       "sn",
	"senegal":       "sn",
	"камерун":       "cm",
	"cameroon":      "cm",
	"ангола":        "ao",
	"angola":        "ao",
	"мозамбик":      "mz",
	"mozambique":    "mz",
	"маврикий":      "mu",
	"mauritius":     "mu",
	"сейшелы":       "sc",
	"seychelles":    "sc",
	"намибия":       "na",
	"namibia":       "na",
	"ботсвана":      "bw",
	"botswana":      "bw",
	"замбия":        "zm",
	"zambia":        "zm",
	"зимбабве":      "zw",
	"zimbabwe":      "zw",
	"руанда":        "rw",
	"rwanda":        "rw",
	"мадагаскар":    "mg",
	"madagascar":    "mg",
	"кот д ивуар":   "ci",
	"ivory coast":   "ci",
	"cote d ivoire": "ci",
}

func foldCountryRune(r rune) rune {
	r = unicode.ToLower(r)
	switch r {
	case 'ё':
		return 'е'
	case 'á', 'à', 'â', 'ä', 'ã', 'å':
		return 'a'
	case 'é', 'è', 'ê', 'ë':
		return 'e'
	case 'í', 'ì', 'î', 'ï', 'ı':
		return 'i'
	case 'ó', 'ò', 'ô', 'ö', 'õ':
		return 'o'
	case 'ú', 'ù', 'û', 'ü':
		return 'u'
	case 'ñ':
		return 'n'
	case 'ç', 'ć', 'č':
		return 'c'
	case 'ş', 'š':
		return 's'
	case 'ğ':
		return 'g'
	case 'ž':
		return 'z'
	case 'ł':
		return 'l'
	case 'ý':
		return 'y'
	default:
		return r
	}
}

func tokenizeCountryName(displayName string) []string {
	var tokens []string
	var cur strings.Builder
	for _, r := range displayName {
		if unicode.IsLetter(r) {
			cur.WriteRune(foldCountryRune(r))
		} else if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// countryFromDisplayName resolves a lowercase ISO-3166 alpha-2 code from a
// country name written in Russian or English inside a proxy's display name
// (e.g. "Нидерланды (Hysteria)" → "nl"). Returns "" when no country name is
// recognized.
func countryFromDisplayName(displayName string) string {
	tokens := tokenizeCountryName(displayName)
	if len(tokens) == 0 {
		return ""
	}
	for i := 0; i < len(tokens); i++ {
		if i > 0 {
			if _, skip := countryNameSkipBefore[tokens[i-1]]; skip {
				continue
			}
		}
		maxN := maxCountryNameWords
		if rem := len(tokens) - i; rem < maxN {
			maxN = rem
		}
		for n := maxN; n >= 1; n-- {
			phrase := strings.Join(tokens[i:i+n], " ")
			if code, ok := countryNameToISO[phrase]; ok {
				return code
			}
		}
	}
	return ""
}
