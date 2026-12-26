package matcher

import (
	"strings"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

// Rule is a pre-normalized watch matcher evaluated in memory against catalogue items.
type Rule struct {
	Name            string
	Notifiers       []string
	ResalePrice     *float64
	Automation      config.Automation
	includeAll      []string
	includeAny      []string
	exclude         []string
	brands          map[string]struct{}
	minPrice        *float64
	maxPrice        *float64
	currency        string
	excludePromoted bool
}

// NewRule compiles a WatchConfig into a fast case-insensitive Rule.
func NewRule(w config.WatchConfig) Rule {
	brands := make(map[string]struct{}, len(w.Brands))
	for _, b := range w.Brands {
		if norm := strings.ToLower(strings.TrimSpace(b)); norm != "" {
			brands[norm] = struct{}{}
		}
	}
	return Rule{
		Name:            w.Name,
		Notifiers:       w.Notifiers,
		ResalePrice:     w.ResalePrice,
		Automation:      w.Automation(),
		includeAll:      normalizeTerms(w.IncludeAll),
		includeAny:      normalizeTerms(w.IncludeAny),
		exclude:         normalizeTerms(w.Exclude),
		brands:          brands,
		minPrice:        w.MinPrice,
		maxPrice:        w.MaxPrice,
		currency:        strings.ToUpper(strings.TrimSpace(w.Currency)),
		excludePromoted: w.ExcludePromoted,
	}
}

// Match returns true when item satisfies all configured constraints of the rule.
func (r Rule) Match(it vinted.Item) bool {
	if r.excludePromoted && it.Promoted {
		return false
	}
	if r.currency != "" && strings.ToUpper(it.Price.CurrencyCode) != r.currency {
		return false
	}
	if r.minPrice != nil || r.maxPrice != nil {
		amount, ok := it.Price.Float()
		if !ok {
			return false
		}
		if r.minPrice != nil && amount < *r.minPrice {
			return false
		}
		if r.maxPrice != nil && amount > *r.maxPrice {
			return false
		}
	}
	if len(r.brands) > 0 {
		brand := strings.ToLower(strings.TrimSpace(it.ItemBox.FirstLine))
		if _, ok := r.brands[brand]; !ok {
			return false
		}
	}
	if len(r.includeAll) == 0 && len(r.includeAny) == 0 && len(r.exclude) == 0 {
		return true
	}

	haystack := searchText(it)
	for _, term := range r.exclude {
		if strings.Contains(haystack, term) {
			return false
		}
	}
	for _, term := range r.includeAll {
		if !strings.Contains(haystack, term) {
			return false
		}
	}
	if len(r.includeAny) > 0 {
		matched := false
		for _, term := range r.includeAny {
			if strings.Contains(haystack, term) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// MuteList drops items from muted sellers or containing muted keywords.
type MuteList struct {
	sellers  map[string]struct{}
	keywords []string
}

// NewMuteList compiles a MuteConfig for in-memory matching.
func NewMuteList(cfg config.MuteConfig) *MuteList {
	cfg = cfg.Normalize()
	sellers := make(map[string]struct{}, len(cfg.Sellers))
	for _, s := range cfg.Sellers {
		sellers[s] = struct{}{}
	}
	return &MuteList{sellers: sellers, keywords: cfg.Keywords}
}

// Match reports whether an item should be hidden. A nil or empty list mutes nothing.
func (m *MuteList) Match(it vinted.Item) bool {
	if m == nil || (len(m.sellers) == 0 && len(m.keywords) == 0) {
		return false
	}
	if _, muted := m.sellers[strings.ToLower(strings.TrimSpace(it.User.Login))]; muted {
		return true
	}
	if len(m.keywords) == 0 {
		return false
	}
	text := searchText(it)
	for _, kw := range m.keywords {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}

// searchText is what keywords are matched against. The condition is added in English because
// anonymous sessions receive it in French.
func searchText(it vinted.Item) string {
	_, condition := it.SizeAndCondition()
	return strings.ToLower(it.Title + " " + it.ItemBox.FirstLine + " " + it.ItemBox.SecondLine + " " + condition)
}

func normalizeTerms(terms []string) []string {
	out := make([]string, 0, len(terms))
	for _, t := range terms {
		if norm := strings.ToLower(strings.TrimSpace(t)); norm != "" {
			out = append(out, norm)
		}
	}
	return out
}
