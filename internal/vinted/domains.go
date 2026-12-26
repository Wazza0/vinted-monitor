package vinted

import (
	"fmt"
	"strings"
)

// EdgeAPIBaseURL is Vinted's global edge catalogue gateway used by the mobile app.
// It accepts the anonymous access_token_web JWT as an Authorization: Bearer token
// and routes requests using the token's portal claim.
const EdgeAPIBaseURL = "https://api.edge.vinted.com"

// Market describes the web and catalogue API hosts for a Vinted region.
type Market struct {
	Code    string
	Domain  string
	APIHost string
	Locale  string
}

// WebBaseURL returns the canonical web origin for session bootstrap and item links.
func (m Market) WebBaseURL() string {
	return "https://www." + m.Domain
}

// APIBaseURL returns the public catalogue API origin for the market.
func (m Market) APIBaseURL() string {
	return "https://" + m.APIHost
}

// Production markets extracted from Vinted's marketplace-web bundle.
// Note: vinted.com (US) routes through api.www.vinted.com rather than api.vinted.com.
var markets = map[string]Market{
	"at": {Code: "at", Domain: "vinted.at", APIHost: "api.vinted.at", Locale: "de-AT"},
	"au": {Code: "au", Domain: "vinted.com.au", APIHost: "api.vinted.com.au", Locale: "en-AU"},
	"be": {Code: "be", Domain: "vinted.be", APIHost: "api.vinted.be", Locale: "fr-BE"},
	"bg": {Code: "bg", Domain: "vinted.bg", APIHost: "api.vinted.bg", Locale: "bg-BG"},
	"cz": {Code: "cz", Domain: "vinted.cz", APIHost: "api.vinted.cz", Locale: "cs-CZ"},
	"de": {Code: "de", Domain: "vinted.de", APIHost: "api.vinted.de", Locale: "de-DE"},
	"dk": {Code: "dk", Domain: "vinted.dk", APIHost: "api.vinted.dk", Locale: "da-DK"},
	"ee": {Code: "ee", Domain: "vinted.ee", APIHost: "api.vinted.ee", Locale: "et-EE"},
	"es": {Code: "es", Domain: "vinted.es", APIHost: "api.vinted.es", Locale: "es-ES"},
	"fi": {Code: "fi", Domain: "vinted.fi", APIHost: "api.vinted.fi", Locale: "fi-FI"},
	"fr": {Code: "fr", Domain: "vinted.fr", APIHost: "api.vinted.fr", Locale: "fr-FR"},
	"gr": {Code: "gr", Domain: "vinted.gr", APIHost: "api.vinted.gr", Locale: "el-GR"},
	"hr": {Code: "hr", Domain: "vinted.hr", APIHost: "api.vinted.hr", Locale: "hr-HR"},
	"hu": {Code: "hu", Domain: "vinted.hu", APIHost: "api.vinted.hu", Locale: "hu-HU"},
	"ie": {Code: "ie", Domain: "vinted.ie", APIHost: "api.vinted.ie", Locale: "en-IE"},
	"it": {Code: "it", Domain: "vinted.it", APIHost: "api.vinted.it", Locale: "it-IT"},
	"lt": {Code: "lt", Domain: "vinted.lt", APIHost: "api.vinted.lt", Locale: "lt-LT"},
	"lu": {Code: "lu", Domain: "vinted.lu", APIHost: "api.vinted.lu", Locale: "fr-LU"},
	"lv": {Code: "lv", Domain: "vinted.lv", APIHost: "api.vinted.lv", Locale: "lv-LV"},
	"nl": {Code: "nl", Domain: "vinted.nl", APIHost: "api.vinted.nl", Locale: "nl-NL"},
	"pl": {Code: "pl", Domain: "vinted.pl", APIHost: "api.vinted.pl", Locale: "pl-PL"},
	"pt": {Code: "pt", Domain: "vinted.pt", APIHost: "api.vinted.pt", Locale: "pt-PT"},
	"ro": {Code: "ro", Domain: "vinted.ro", APIHost: "api.vinted.ro", Locale: "ro-RO"},
	"se": {Code: "se", Domain: "vinted.se", APIHost: "api.vinted.se", Locale: "sv-SE"},
	"si": {Code: "si", Domain: "vinted.si", APIHost: "api.vinted.si", Locale: "sl-SI"},
	"sk": {Code: "sk", Domain: "vinted.sk", APIHost: "api.vinted.sk", Locale: "sk-SK"},
	"uk": {Code: "uk", Domain: "vinted.co.uk", APIHost: "api.vinted.co.uk", Locale: "en-GB"},
	"us": {Code: "us", Domain: "vinted.com", APIHost: "api.www.vinted.com", Locale: "en-US"},
}

// LookupMarket resolves a market code (e.g. "uk", "fr", "us") or domain (e.g. "vinted.co.uk").
func LookupMarket(codeOrDomain string) (Market, error) {
	key := strings.ToLower(strings.TrimSpace(codeOrDomain))
	if m, ok := markets[key]; ok {
		return m, nil
	}
	trimmed := strings.TrimPrefix(key, "www.")
	for _, m := range markets {
		if m.Domain == trimmed {
			return m, nil
		}
	}
	return Market{}, fmt.Errorf("unknown Vinted market %q", codeOrDomain)
}

// SupportedMarketCodes returns all known market codes sorted alphabetically.
func SupportedMarketCodes() []string {
	codes := make([]string, 0, len(markets))
	for k := range markets {
		codes = append(codes, k)
	}
	sortStrings(codes)
	return codes
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}
