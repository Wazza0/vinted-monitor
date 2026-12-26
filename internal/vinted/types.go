package vinted

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Envelope holds the error fields Vinted can include in a 200 response.
type Envelope struct {
	Code    APICode `json:"code,omitempty"`
	Message string  `json:"message,omitempty"`
}

func (e *Envelope) apiError() (int, string) { return int(e.Code), e.Message }

// APICode is Vinted's in-band status, where zero means success. A value that is not a
// number is ignored so that it can never make a usable response fail to decode.
type APICode int

func (c *APICode) UnmarshalJSON(data []byte) error {
	n, err := strconv.Atoi(strings.Trim(string(data), `"`))
	if err != nil {
		n = CodeSuccess
	}
	*c = APICode(n)
	return nil
}

// CatalogResponse matches the JSON returned by GET /svc-catalogue/items.
type CatalogResponse struct {
	Envelope
	Items      []Item     `json:"items"`
	Pagination Pagination `json:"pagination"`
}

// Pagination holds server paging metadata.
type Pagination struct {
	CurrentPage  int   `json:"current_page"`
	PerPage      int   `json:"per_page"`
	Time         int64 `json:"time"`
	TotalEntries int   `json:"total_entries"`
	TotalPages   int   `json:"total_pages"`
}

// Item holds the fields used for matching, deduplication, and notifications.
type Item struct {
	ID             int64   `json:"id"`
	Title          string  `json:"title"`
	URL            string  `json:"url"`
	Price          Money   `json:"price"`
	ServiceFee     Money   `json:"service_fee"`
	TotalItemPrice Money   `json:"total_item_price"`
	Promoted       bool    `json:"promoted"`
	FavouriteCount int     `json:"favourite_count"`
	ViewCount      int     `json:"view_count"`
	User           User    `json:"user"`
	Photo          Photo   `json:"photo"`
	ItemBox        ItemBox `json:"item_box"`
	// Photos is only decoded to be counted.
	Photos []struct{} `json:"photos,omitempty"`
}

// lineSeparator splits the size from the condition in ItemBox.SecondLine.
const lineSeparator = " \u00b7 "

// SizeAndCondition splits Vinted's combined line. Items without a size carry only a condition.
// Known condition labels come back in English, because the anonymous session is always
// served French ones.
func (it Item) SizeAndCondition() (size, condition string) {
	size, condition, ok := cutLast(strings.TrimSpace(it.ItemBox.SecondLine), lineSeparator)
	if !ok {
		size, condition = "", size
	}
	condition = strings.TrimSpace(condition)
	if label, ok := conditionLabels[strings.ToLower(condition)]; ok {
		condition = label
	}
	return strings.TrimSpace(size), condition
}

// Details is the size and condition as one line, with the condition in English.
func (it Item) Details() string {
	size, condition := it.SizeAndCondition()
	if size == "" {
		return condition
	}
	return size + lineSeparator + condition
}

func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

var conditionLabels = map[string]string{
	"neuf avec étiquette": "New with tags",
	"neuf sans étiquette": "New without tags",
	"très bon état":       "Very good",
	"bon état":            "Good",
	"satisfaisant":        "Satisfactory",
}

// Money decodes string or numeric amounts cleanly.
type Money struct {
	Amount       string `json:"amount"`
	CurrencyCode string `json:"currency_code"`
}

// Float parses Amount as a float64, returning (0, false) if unset or invalid.
func (m Money) Float() (float64, bool) {
	if strings.TrimSpace(m.Amount) == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(m.Amount), 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func (m *Money) UnmarshalJSON(data []byte) error {
	var raw struct {
		Amount       json.RawMessage `json:"amount"`
		CurrencyCode string          `json:"currency_code"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.CurrencyCode = raw.CurrencyCode
	trimmed := strings.TrimSpace(string(raw.Amount))
	if trimmed == "" || trimmed == "null" {
		m.Amount = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(raw.Amount, &s); err == nil {
		m.Amount = s
		return nil
	}
	m.Amount = trimmed
	return nil
}

// User holds basic seller metadata included on catalogue items.
type User struct {
	ID       int64  `json:"id"`
	Login    string `json:"login"`
	Business bool   `json:"business"`
}

// Photo holds the main item thumbnail URLs.
type Photo struct {
	URL         string `json:"url"`
	FullSizeURL string `json:"full_size_url"`
}

// ItemBox holds Vinted's pre-formatted brand, size, and condition lines.
type ItemBox struct {
	FirstLine  string `json:"first_line"`
	SecondLine string `json:"second_line"`
}

// AbsoluteURL resolves the item's relative path against the market web origin.
func (it Item) AbsoluteURL(webBaseURL string) string {
	if strings.HasPrefix(it.URL, "http://") || strings.HasPrefix(it.URL, "https://") {
		return it.URL
	}
	base := strings.TrimRight(webBaseURL, "/")
	if strings.HasPrefix(it.URL, "/") {
		return base + it.URL
	}
	return base + "/" + it.URL
}

// ImageURL returns the best available photo URL.
func (it Item) ImageURL() string {
	if it.Photo.URL != "" {
		return it.Photo.URL
	}
	return it.Photo.FullSizeURL
}
