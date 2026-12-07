package ebay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	listPath     = "/mye/myebay/ajax/v2/purchase/mp/get"
	listQuery    = "modules=ALL_TRANSACTIONS&moduleId=122164&pg=purchase&mp=purchase-module-v2&type=v2"
	listPageSize = 25
	ordersModule = "ALL_TRANSACTIONS"
	orderType    = "PurchaseActivityCard"

	orderDateLayout = "Jan 2, 2006"
)

// orderNumber finds an eBay order number anywhere in a response.
var orderNumber = regexp.MustCompile(`\b\d{2}-\d{5}-\d{5}\b`)

var filterPattern = regexp.MustCompile(`^[A-Z0-9_]+$`)

// yearFilters is indexed by how many years ago the calendar year was.
var yearFilters = []string{
	FilterCurrentYear, FilterLastYear, "TWO_YEARS_AGO", "THREE_YEARS_AGO", "FOUR_YEARS_AGO",
	"FIVE_YEARS_AGO", "SIX_YEARS_AGO", "SEVEN_YEARS_AGO", "EIGHT_YEARS_AGO", "NINE_YEARS_AGO",
}

// ListOrders fetches one page of the purchase history. A page past the end has
// no orders and is not an error.
func (c *Client) ListOrders(ctx context.Context, opts ListOptions) (ListPage, error) {
	page := max(opts.Page, 1)
	query := listQuery + "&page=" + strconv.Itoa(page)
	if opts.Filter != "" {
		if !filterPattern.MatchString(opts.Filter) {
			return ListPage{}, fmt.Errorf("ebay: invalid list filter %q", opts.Filter)
		}
		query += "&filter=year_filter:" + opts.Filter
	}
	var out ListPage
	err := c.get(ctx, c.baseURL, wwwHost, listPath, query, "application/json", func(body []byte) error {
		var err error
		out, err = parseListPage(body)
		return err
	})
	if err != nil {
		return ListPage{}, fmt.Errorf("list orders (page %d): %w", page, err)
	}
	c.logger.Debug("Listed eBay orders", "filter", opts.Filter, "page", page, "orders", len(out.Orders), "has_more", out.HasMore)
	return out, nil
}

// ListRange returns every order placed from start through end, newest first.
// Both bounds are inclusive calendar dates, read in each value's own location.
// eBay keeps about ten calendar years of history; older years are skipped.
func (c *Client) ListRange(ctx context.Context, start, end time.Time) ([]OrderSummary, error) {
	first, last := dateOnly(start), dateOnly(end)
	if last.Before(first) {
		return nil, fmt.Errorf("ebay: range end %s is before start %s", last.Format(time.DateOnly), first.Format(time.DateOnly))
	}

	var orders []OrderSummary
	index := map[string]int{}
	for i, filter := range c.filtersFor(first, last) {
		if i > 0 {
			if err := c.pause(ctx); err != nil {
				return nil, err
			}
		}
		if err := c.walkFilter(ctx, filter, first, func(o OrderSummary) {
			if !o.OrderDate.Before(first) && !o.OrderDate.After(last) {
				orders = addOrder(orders, index, o)
			}
		}); err != nil {
			return nil, err
		}
	}
	return orders, nil
}

// walkFilter visits a filter's orders page by page until the history ends or
// reaches orders older than first. Pages are sorted newest first.
func (c *Client) walkFilter(ctx context.Context, filter string, first time.Time, visit func(OrderSummary)) error {
	seen := map[string]bool{}
	for page := 1; ; page++ {
		if page > 1 {
			if err := c.pause(ctx); err != nil {
				return err
			}
		}
		res, err := c.ListOrders(ctx, ListOptions{Filter: filter, Page: page})
		if err != nil {
			return err
		}
		// A page with nothing new also ends the walk, in case eBay repeats the
		// last page instead of returning an empty one.
		progress, reachedStart := false, false
		for _, o := range res.Orders {
			progress = progress || !seen[o.ID]
			seen[o.ID] = true
			reachedStart = reachedStart || o.OrderDate.Before(first)
			visit(o)
		}
		if !progress || reachedStart || !res.HasMore {
			return nil
		}
	}
}

func (c *Client) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.pageDelay):
		return nil
	}
}

// filtersFor picks the filter words that cover first through last, newest
// first.
func (c *Client) filtersFor(first, last time.Time) []string {
	today := dateOnly(c.now().In(ebayLocation()))
	// One day short of 60, so the boundary day cannot fall outside the window.
	if !first.Before(today.AddDate(0, 0, -59)) {
		return []string{FilterLast60Days}
	}
	var filters []string
	for year := min(last.Year(), today.Year()); year >= first.Year(); year-- {
		ago := today.Year() - year
		if ago >= len(yearFilters) {
			c.logger.Warn("eBay purchase history does not go back to the requested start", "start", first.Format(time.DateOnly), "oldest_year", year+1)
			break
		}
		filters = append(filters, yearFilters[ago])
	}
	return filters
}

// ebayLocation is the zone eBay's US site uses for calendar dates.
func ebayLocation() *time.Location {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return time.FixedZone("PST", -8*60*60)
	}
	return loc
}

func dateOnly(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// addOrder appends o, or merges its items into the order already present under
// the same ID. eBay can show one order as several cards, one per item.
func addOrder(orders []OrderSummary, index map[string]int, o OrderSummary) []OrderSummary {
	i, ok := index[o.ID]
	if !ok {
		index[o.ID] = len(orders)
		return append(orders, o)
	}
	for _, item := range o.Items {
		if !slices.Contains(orders[i].Items, item) {
			orders[i].Items = append(orders[i].Items, item)
		}
	}
	return orders
}

// Wire types for the list endpoint. Only the fields used are declared.

type listResponse struct {
	IsSignin *bool `json:"isSignin"`
	Modules  *struct {
		River []struct {
			Locator string `json:"moduleLocator"`
			Data    struct {
				Items      []listItem `json:"items"`
				Pagination struct {
					Next struct {
						Action struct {
							URL string `json:"URL"`
						} `json:"action"`
					} `json:"next"`
				} `json:"pagination"`
			} `json:"data"`
		} `json:"RIVER"`
	} `json:"modules"`
}

type listItem struct {
	Type             string     `json:"_type"`
	ItemCards        []itemCard `json:"itemCards"`
	PrimaryMessage   []textNode `json:"primaryMessage"`
	SecondaryMessage []textNode `json:"secondaryMessage"`
}

type itemCard struct {
	ListingID       string   `json:"listingId"`
	Title           textNode `json:"title"`
	AdditionalPrice struct {
		Value struct {
			Value json.Number `json:"value"`
		} `json:"value"`
	} `json:"additionalPrice"`
	Myb struct {
		OrderID    string     `json:"orderId"`
		SellerInfo []textNode `json:"sellerInfo"`
	} `json:"__myb"`
}

// textNode is eBay's TextualDisplay. Null spans decode to empty text.
type textNode struct {
	TextSpans []struct {
		Text string `json:"text"`
	} `json:"textSpans"`
}

func (n textNode) String() string {
	var b strings.Builder
	for _, s := range n.TextSpans {
		b.WriteString(s.Text)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func parseListPage(body []byte) (ListPage, error) {
	var resp listResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		if bytes.Contains(body, []byte(botCheckPath)) {
			return ListPage{}, ErrCaptcha
		}
		// The decoder's error can quote response content, so it is not wrapped.
		return ListPage{}, fmt.Errorf("%w: order list is not the expected JSON", ErrUnexpectedResponse)
	}
	if resp.IsSignin != nil && !*resp.IsSignin {
		return ListPage{}, ErrAuthRequired
	}
	if resp.IsSignin == nil || resp.Modules == nil {
		return ListPage{}, fmt.Errorf("%w: order list lacks isSignin or modules", ErrUnexpectedResponse)
	}

	var page ListPage
	index := map[string]int{}
	hasOrdersModule := false
	refundOnly := 0
	for _, module := range resp.Modules.River {
		hasOrdersModule = hasOrdersModule || module.Locator == ordersModule
		cards := 0
		for _, item := range module.Data.Items {
			// Promotional modules sit among the orders and have no item cards.
			if len(item.ItemCards) == 0 {
				if item.Type == orderType {
					return ListPage{}, fmt.Errorf("%w: order has no item cards", ErrUnexpectedResponse)
				}
				continue
			}
			order, err := item.summary()
			if errors.Is(err, errRefundOnly) {
				cards++
				refundOnly++
				continue
			}
			if err != nil {
				return ListPage{}, err
			}
			cards++
			page.Orders = addOrder(page.Orders, index, order)
		}
		if cards >= listPageSize || (cards > 0 && module.Data.Pagination.Next.Action.URL != "") {
			page.HasMore = true
		}
	}
	// Without these checks, a changed page would look like an empty history.
	if !hasOrdersModule {
		return ListPage{}, fmt.Errorf("%w: order list has no orders module", ErrUnexpectedResponse)
	}
	if len(page.Orders) == 0 && refundOnly == 0 && orderNumber.Match(body) {
		return ListPage{}, fmt.Errorf("%w: order list has orders that cannot be read", ErrUnexpectedResponse)
	}
	return page, nil
}

// errRefundOnly marks a card that shows a refund date but no order date. eBay
// shows such cards for fully refunded orders in older years. Without the order
// date the order cannot be placed in a range, so the card is left out.
var errRefundOnly = errors.New("order card shows only a refund date")

// summary converts one card. A missing ID, date or total is an error rather
// than a zero value, because a wrong amount would be worse than a failed sync.
func (it listItem) summary() (OrderSummary, error) {
	card := it.ItemCards[0]
	o := OrderSummary{ID: card.Myb.OrderID, Seller: sellerName(card.Myb.SellerInfo)}
	if o.ID == "" {
		o.ID = labeledText(it.SecondaryMessage, "order number")
	}
	if o.ID == "" {
		return OrderSummary{}, fmt.Errorf("%w: order card has no order number", ErrUnexpectedResponse)
	}
	if len(it.PrimaryMessage) > 0 {
		o.Status = it.PrimaryMessage[0].String()
	}

	orderDate := labeledText(it.SecondaryMessage, "order date")
	if orderDate == "" && labeledText(it.SecondaryMessage, "refund date") != "" {
		return OrderSummary{}, errRefundOnly
	}
	date, err := time.Parse(orderDateLayout, orderDate)
	if err != nil {
		return OrderSummary{}, fmt.Errorf("%w: order %s has no readable order date", ErrUnexpectedResponse, o.ID)
	}
	o.OrderDate = date

	// An unreadable total, such as one in an unknown currency, stays empty so
	// that one order does not block the whole list.
	if total, currency, ok := parseMoney(labeledText(it.SecondaryMessage, "order total")); ok {
		o.Total, o.Currency = total, currency
	}

	for _, card := range it.ItemCards {
		// The item price is informational, so a missing one stays 0.
		price, _ := card.AdditionalPrice.Value.Value.Float64()
		o.Items = append(o.Items, SummaryItem{ListingID: card.ListingID, Title: card.Title.String(), Price: price})
	}
	return o, nil
}

// labeledText returns the text node that follows the "label:" node.
func labeledText(nodes []textNode, label string) string {
	for i := 0; i+1 < len(nodes); i++ {
		if strings.EqualFold(strings.TrimRight(nodes[i].String(), ": "), label) {
			return nodes[i+1].String()
		}
	}
	return ""
}

// sellerName reads ["Sold by: ", "name"].
func sellerName(nodes []textNode) string {
	if name := labeledText(nodes, "sold by"); name != "" {
		return name
	}
	for _, n := range nodes {
		if name, ok := strings.CutPrefix(n.String(), "Sold by:"); ok {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

// moneyPattern matches "US $1,234.56" with optional trailing text such as a
// parenthesized note.
var moneyPattern = regexp.MustCompile(`^([A-Z]{0,3}) ?([$£€]?) ?(\d{1,3}(?:,\d{3})+|\d+)(\.\d{1,2})?(?:$|[^\d.,])`)

var currencyByPrefix = map[string]string{
	"$": "USD", "US$": "USD", "C$": "CAD", "CA$": "CAD", "AU$": "AUD", "HK$": "HKD", "NZ$": "NZD", "S$": "SGD", "SG$": "SGD",
	"MX$": "MXN", "£": "GBP", "€": "EUR",
}

func parseMoney(s string) (amount float64, currency string, ok bool) {
	m := moneyPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, "", false
	}
	currency = currencyByPrefix[m[1]+m[2]]
	if currency == "" && len(m[1]) == 3 {
		currency = m[1]
	}
	if currency == "" {
		return 0, "", false
	}
	amount, err := strconv.ParseFloat(strings.ReplaceAll(m[3], ",", "")+m[4], 64)
	return amount, currency, err == nil
}
