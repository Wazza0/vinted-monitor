package hub

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// ExportKinds lists the record types ExportCSV can write.
var ExportKinds = []string{"deals", "inventory", "orders"}

// ExportCSV writes every record of the given kind as spreadsheet-ready CSV. The output
// starts with a UTF-8 byte order mark so Excel reads accents and currency signs correctly.
func (s *Store) ExportCSV(w io.Writer, kind string) error {
	var rows [][]string
	switch kind {
	case "deals":
		rows = append(rows, []string{"id", "saved_at", "status", "title", "brand", "details", "seller", "market",
			"currency", "listed_price", "total_price", "buy_cost", "resale_price", "est_profit", "est_roi_percent", "watch", "url", "notes"})
		for _, d := range s.ListDeals("", "") {
			rows = append(rows, []string{csvID(d.ID), csvTime(d.CreatedAt), d.Status, csvText(d.Title), csvText(d.Brand),
				csvText(d.Details), csvText(d.Seller), d.Market, csvText(d.Currency), csvMoney(d.ListedPrice), csvMoney(d.TotalPrice),
				csvMoneyPtr(d.TargetBuyPrice), csvMoneyPtr(d.EstResalePrice), csvMoneyPtr(d.EstProfit), csvMoneyPtr(d.EstROIPercent),
				csvText(d.Watch), csvText(d.URL), csvText(d.Notes)})
		}
	case "inventory":
		rows = append(rows, []string{"id", "added_at", "status", "title", "brand", "category", "size", "sku", "currency",
			"list_price", "buy_price", "quantity_available", "views", "favourites", "sold_at", "sold_price", "vinted_item_id", "url", "notes"})
		for _, it := range s.ListInventory("", "") {
			soldAt := ""
			if it.SoldAt != nil {
				soldAt = csvTime(*it.SoldAt)
			}
			rows = append(rows, []string{csvID(it.ID), csvTime(it.CreatedAt), it.Status, csvText(it.Title), csvText(it.Brand),
				csvText(it.Category), csvText(it.Size), csvText(it.SKU), csvText(it.Currency), csvMoney(it.Price), csvMoneyPtr(it.BuyPrice),
				strconv.Itoa(it.QuantityAvailable), strconv.Itoa(it.Views), strconv.Itoa(it.Favourites), soldAt,
				csvMoneyPtr(it.SoldPrice), csvText(it.VintedItemID), csvText(it.VintedURL), csvText(it.Notes)})
		}
	case "orders":
		rows = append(rows, []string{"id", "sold_at", "status", "item", "buyer", "market", "currency", "sale_price",
			"shipping_cost", "net_revenue", "buy_price", "profit", "tracking_number", "vinted_order_id"})
		for _, o := range s.ListOrders("") {
			buyer := o.BuyerUsername
			if buyer == "" {
				buyer = o.BuyerName
			}
			rows = append(rows, []string{csvID(o.ID), csvTime(o.CreatedAt), o.Status, csvText(o.ItemTitle), csvText(buyer),
				o.Market, csvText(o.Currency), csvMoney(o.SalePrice), csvMoney(o.ShippingCost), csvMoney(o.NetRevenue),
				csvMoneyPtr(o.BuyPriceAtSale), csvMoneyPtr(o.Profit), csvText(o.TrackingNumber), csvText(o.PlatformOrderID)})
		}
	default:
		return fmt.Errorf("unknown export %q (want %s)", kind, strings.Join(ExportKinds, ", "))
	}

	if _, err := io.WriteString(w, "\ufeff"); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.WriteAll(rows); err != nil {
		return err
	}
	return cw.Error()
}

// ExportJSON returns the full hub state in the format NewStore loads, so a backup can be
// restored by pointing -hub-data at it.
func (s *Store) ExportJSON() ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// csvText neutralizes spreadsheet formulas: listing titles and usernames come from
// strangers, and a cell starting with one of these characters runs as a formula in Excel.
func csvText(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

func csvID(id int64) string { return strconv.FormatInt(id, 10) }

func csvTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") }

func csvMoney(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }

func csvMoneyPtr(v *float64) string {
	if v == nil {
		return ""
	}
	return csvMoney(*v)
}
