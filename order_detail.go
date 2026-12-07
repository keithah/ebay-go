package ebay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	orderHost      = "order.ebay.com"
	orderPath      = "/ord/show"
	placedAtLayout = "Jan 2, 2006 at 3:04 PM"
)

var (
	orderIDPattern = regexp.MustCompile(`^\d+(?:-\d+)+$`)
	statePattern   = regexp.MustCompile(`window\.__APP_INITIAL_STATE__\s*=\s*`)

	// Every eBay page links to the sign-in host, so only a sign-in title or
	// form counts as a sign-in page.
	signinPagePattern = regexp.MustCompile(`(?i)<title>\s*sign in\b|<form\b[^>]*\b(?:id|action)="[^"]*signin`)

	// The gaps allow any apostrophe, including a JSON escape.
	notFoundPattern = regexp.MustCompile(`(?i)(?:could not|couldn.{1,6}t|cannot|can.{1,6}t|unable to) (?:find|locate) [^"]{0,30}\border\b|\border [^"]{0,30}(?:not found|not exist|doesn.{1,6}t exist)`)

	canceledPattern   = regexp.MustCompile(`(?i)\border (?:was |has been |is )?cancell?ed\b`)
	itemCountPattern  = regexp.MustCompile(`^\d+ items?$`)
	quantityPattern   = regexp.MustCompile(`(?i)^(?:quantity|qty)\b[: ]*(.*)$`)
	unitPricePattern  = regexp.MustCompile(`(?i)^unit price\b[: ]*(.*)$`)
	conditionPattern  = regexp.MustCompile(`(?i)^(?:brand new|new|like new|open box|used|pre-?owned|(?:certified|excellent|very good|good|seller)\b.*refurbished|refurbished|very good|good|acceptable|for parts|graded|ungraded)\b[^:]*$`)
	discountRowWords  = []string{"discount", "coupon"}
	shippingRowLabels = []string{"shipping", "shipping and handling", "shipping & handling"}
	taxRowLabels      = []string{"tax", "sales tax"}
)

// ValidOrderID reports whether id has the form of an eBay order number, such as
// 12-34567-89012. GetOrder makes no request for any other ID.
func ValidOrderID(id string) bool { return orderIDPattern.MatchString(id) }

// OrderURL returns the address of an order's page, for use in a browser that is
// signed in to the same account.
func OrderURL(id string) string {
	return DefaultOrderBaseURL + orderPath + "?orderId=" + url.QueryEscape(id)
}

// GetOrder loads one order's detail page. Rather than a partial order, it
// returns ErrUnexpectedResponse when a required value is missing and
// ErrUnsupportedOrder when the amounts do not add up.
func (c *Client) GetOrder(ctx context.Context, orderID string) (OrderDetail, error) {
	if !ValidOrderID(orderID) {
		return OrderDetail{}, fmt.Errorf("%w %q", ErrInvalidOrderID, orderID)
	}
	var out OrderDetail
	err := c.get(ctx, c.orderBaseURL, orderHost, orderPath, "orderId="+orderID, "text/html", func(body []byte) error {
		var err error
		out, err = parseOrderPage(body, orderID)
		return err
	})
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		err = ErrOrderNotFound
	}
	if err != nil {
		return OrderDetail{}, fmt.Errorf("get order %s: %w", orderID, err)
	}
	c.logger.Debug("Fetched eBay order", "order_id", out.ID, "items", len(out.Items))
	return out, nil
}

// Wire types for the page state. Only the fields used are declared.

type labelsValues struct {
	Labels []textNode `json:"labels"`
	Values []textNode `json:"values"`
}

type dataSection struct {
	DataItems []labelsValues `json:"dataItems"`
}

type orderInfoModule struct {
	Sections []dataSection `json:"sections"`
}

type paymentInfoModule struct {
	PaymentLineItems []dataSection `json:"paymentLineItems"`
	OrderTotal       dataSection   `json:"orderTotal"`
}

type shipmentModule struct {
	Containers []struct {
		Cards []struct {
			ItemCardContainer struct {
				Cards []orderItemCard `json:"cards"`
			} `json:"itemCardContainer"`
		} `json:"cards"`
	} `json:"containers"`
}

type orderItemCard struct {
	ListingID string `json:"listingId"`
	Action    struct {
		Params struct {
			TransactionID json.RawMessage `json:"transactionId"`
		} `json:"params"`
	} `json:"action"`
	Title   textNode   `json:"title"`
	Aspects []textNode `json:"aspectValuesList"`
	Price   textNode   `json:"unitPrice"`
}

type printerModule struct {
	Tables []struct {
		Rows []struct {
			Cells []struct {
				Section dataSection `json:"section"`
			} `json:"cells"`
		} `json:"rows"`
	} `json:"tables"`
}

type statusModule struct {
	Message struct {
		AdditionalText []textNode `json:"additionalText"`
	} `json:"message"`
}

func unexpected(reason string) error {
	return fmt.Errorf("%w: %s", ErrUnexpectedResponse, reason)
}

func unsupported(reason string) error {
	return fmt.Errorf("%w: %s", ErrUnsupportedOrder, reason)
}

// pageState decodes the modules embedded in the page. The decoder's errors can
// quote page content, so they are not wrapped.
func pageState(body []byte) (map[string]json.RawMessage, error) {
	loc := statePattern.FindIndex(body)
	if loc == nil {
		switch {
		case bytes.Contains(body, []byte(botCheckPath)):
			return nil, ErrCaptcha
		case bytes.Contains(body, []byte("pages.ebay.com/limitexceeded")):
			return nil, ErrDailyLimit
		case signinPagePattern.Match(body):
			return nil, ErrAuthRequired
		}
		return nil, unexpected("order page has no embedded state")
	}
	var state struct {
		Modules map[string]json.RawMessage `json:"modules"`
	}
	// A Decoder stops after the first value; more script follows it.
	if json.NewDecoder(bytes.NewReader(body[loc[1]:])).Decode(&state) != nil || state.Modules == nil {
		return nil, unexpected("order page state is not the expected JSON")
	}
	delete(state.Modules, "deliveryAddress")
	return state.Modules, nil
}

func parseOrderPage(body []byte, orderID string) (OrderDetail, error) {
	modules, err := pageState(body)
	if err != nil {
		return OrderDetail{}, err
	}
	if modules["orderInfo"] == nil && modules["paymentInfo"] == nil {
		for _, raw := range modules {
			if notFoundPattern.Match(raw) {
				return OrderDetail{}, ErrOrderNotFound
			}
		}
	}

	var info orderInfoModule
	var payment paymentInfoModule
	var shipment shipmentModule
	for name, dst := range map[string]any{"orderInfo": &info, "paymentInfo": &payment, "shipment": &shipment} {
		if json.Unmarshal(modules[name], dst) != nil {
			return OrderDetail{}, unexpected("order page has no readable " + name + " module")
		}
	}

	o := OrderDetail{ID: rowText(info.Sections, "order number"), Seller: rowText(info.Sections, "sold by")}
	if o.ID != orderID {
		return OrderDetail{}, unexpected("page does not show the requested order")
	}
	if o.PlacedAt, err = time.Parse(placedAtLayout, rowText(info.Sections, "time placed")); err != nil {
		return OrderDetail{}, unexpected("order has no readable time placed")
	}
	o.readNotes(modules)
	if err := o.readAmounts(payment); err != nil {
		return OrderDetail{}, err
	}
	if err := o.readItems(shipment); err != nil {
		return OrderDetail{}, err
	}
	return o, nil
}

// readNotes fills the informational fields, which stay empty when absent.
func (o *OrderDetail) readNotes(modules map[string]json.RawMessage) {
	var printer printerModule
	if json.Unmarshal(modules["printerFriendly"], &printer) == nil {
		var sections []dataSection
		for _, table := range printer.Tables {
			for _, row := range table.Rows {
				for _, cell := range row.Cells {
					sections = append(sections, cell.Section)
				}
			}
		}
		o.PaymentMethod = rowText(sections, "payment method")
		if paidOn, err := time.Parse(orderDateLayout, rowText(sections, "paid on")); err == nil {
			o.PaidOn = paidOn
		}
	}

	// The banner's module name ends in a number that varies.
	var names []string
	for name := range modules {
		if strings.HasPrefix(name, "statusMessage") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		var status statusModule
		if json.Unmarshal(modules[name], &status) != nil || len(status.Message.AdditionalText) == 0 {
			continue
		}
		// Later entries are links such as "See return details".
		text := status.Message.AdditionalText[0].String()
		if o.Status == "" {
			o.Status = text
		}
		o.Canceled = o.Canceled || canceledPattern.MatchString(text)
	}
}

// readAmounts reads the payment summary and checks that it adds up, which
// catches a renamed or unknown row that would otherwise count as zero.
func (o *OrderDetail) readAmounts(payment paymentInfoModule) error {
	var hasSubtotal, hasTotal, hasShipping, hasTax bool
	var shippingDiscount, otherCharges float64
	renamed := false
	for _, section := range append(slices.Clone(payment.PaymentLineItems), payment.OrderTotal) {
		for _, row := range section.DataItems {
			label := row.label()
			var dst *float64
			switch {
			case itemCountPattern.MatchString(label), label == "subtotal":
				if hasSubtotal {
					return unexpected("order has more than one items subtotal")
				}
				dst, hasSubtotal = &o.ItemsSubtotal, true
			case slices.ContainsFunc(discountRowWords, func(w string) bool { return strings.Contains(label, w) }):
				// The label can hold a coupon code, so errors do not quote it.
				dst = &o.Discount
				if strings.Contains(label, "shipping") {
					dst = &shippingDiscount
				}
				label = "discount"
			case slices.Contains(shippingRowLabels, label):
				dst, hasShipping = &o.Shipping, true
			case slices.Contains(taxRowLabels, label):
				dst, hasTax = &o.Tax, true
			case label == "amount paid":
				dst = &o.AmountPaid
			case label == "total refunded":
				dst = &o.TotalRefunded
			case label == "order total":
				if hasTotal {
					return unexpected("order has more than one order total")
				}
				dst, hasTotal = &o.OrderTotal, true
			default:
				if amount, _, ok := parseAmount(row.value()); ok {
					otherCharges = roundCents(otherCharges + amount)
					renamed = renamed || (amount > 0 && (strings.Contains(label, "tax") || strings.Contains(label, "shipping")))
				}
				continue
			}
			amount, err := o.amount(row.value(), label)
			if err != nil {
				return err
			}
			if dst == &o.Discount || dst == &shippingDiscount || dst == &o.TotalRefunded {
				amount = math.Abs(amount)
			} else if amount < 0 {
				return unexpected("order has a negative " + label)
			}
			*dst = roundCents(*dst + amount)
		}
	}
	// Any part of a shipping discount above the shipping cost lowers the items.
	offShipping := min(shippingDiscount, o.Shipping)
	o.Shipping = roundCents(o.Shipping - offShipping)
	o.Discount = roundCents(o.Discount + shippingDiscount - offShipping)

	if !hasSubtotal || !hasTotal {
		return unexpected("order has no items subtotal or no order total")
	}

	// An order canceled before payment shows prices but charges nothing.
	if o.Canceled && o.Charged() == 0 && o.TotalRefunded == 0 {
		return nil
	}
	if sum := o.ItemsSubtotal - o.Discount + o.Shipping + o.Tax; !sameAmount(sum, o.Charged()) {
		// If shipping or tax is missing and the charge is higher than the known
		// rows, eBay probably renamed or moved that row. Otherwise the order has
		// a row of its own, such as a credit or an import charge.
		isFee := !renamed && sameAmount(sum+otherCharges, o.Charged())
		if o.Charged() > sum && (!hasShipping || !hasTax) && !isFee {
			return unexpected("order has a charge that its known rows do not explain")
		}
		return unsupported("order amounts do not add up to the amount charged")
	}
	return nil
}

// readItems collects the purchased items. An item can appear on several cards,
// for example under both its return and its delivery.
func (o *OrderDetail) readItems(shipment shipmentModule) error {
	// For a quantity above one, the card's price has been seen to be the line
	// total even though the page calls it the unit price. Both readings are
	// kept, and the items subtotal decides between them.
	var asTotal, asUnit []LineItem
	seen := map[string]bool{}
	for _, container := range shipment.Containers {
		for _, group := range container.Cards {
			for _, card := range group.ItemCardContainer.Cards {
				key := card.ListingID + "/" + string(card.Action.Params.TransactionID)
				if card.ListingID == "" || card.Title.String() == "" || seen[key] {
					continue
				}
				seen[key] = true
				total, unit, err := o.lineItem(card)
				if err != nil {
					return err
				}
				asTotal, asUnit = append(asTotal, total), append(asUnit, unit)
			}
		}
	}
	if len(asTotal) == 0 {
		return unexpected("order has no items")
	}
	for _, items := range [][]LineItem{asTotal, asUnit} {
		sum := 0.0
		for _, item := range items {
			sum += item.LineTotal
		}
		if sameAmount(sum, o.ItemsSubtotal) {
			o.Items = items
			return nil
		}
	}
	return unsupported("item prices do not add up to the items subtotal")
}

// lineItem converts a card, reading its price once as the line total and once
// as the unit price. A unit price stated in the item's text settles it.
func (o *OrderDetail) lineItem(card orderItemCard) (asTotal, asUnit LineItem, err error) {
	item := LineItem{ListingID: card.ListingID, Title: card.Title.String(), Quantity: 1}
	stated := 0.0
	for _, aspect := range card.Aspects {
		text := aspect.String()
		if m := quantityPattern.FindStringSubmatch(text); m != nil {
			n, convErr := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
			if convErr != nil || n < 1 {
				return LineItem{}, LineItem{}, unexpected("item has an unreadable quantity")
			}
			item.Quantity = n
		} else if m := unitPricePattern.FindStringSubmatch(text); m != nil {
			if stated, err = o.amount(m[1], "unit price"); err != nil {
				return LineItem{}, LineItem{}, err
			}
		} else if item.Condition == "" && conditionPattern.MatchString(text) {
			item.Condition = text
		}
	}
	price, err := o.amount(card.Price.String(), "item price")
	if err != nil {
		return LineItem{}, LineItem{}, err
	}
	if price < 0 || stated < 0 {
		return LineItem{}, LineItem{}, unexpected("item has a negative price")
	}

	quantity := float64(item.Quantity)
	asTotal, asUnit = item, item
	asTotal.LineTotal, asTotal.UnitPrice = price, roundCents(price/quantity)
	asUnit.LineTotal, asUnit.UnitPrice = roundCents(price*quantity), price
	if stated > 0 {
		asTotal.UnitPrice = stated
		// A stated unit price is rounded, so a line total near the product is
		// more exact than the product.
		if math.Abs(price-stated*quantity) > 0.005*quantity+0.001 {
			asTotal.LineTotal = roundCents(stated * quantity)
		}
		asUnit = asTotal
	}
	return asTotal, asUnit, nil
}

// amount parses text and checks that the whole order uses one currency.
func (o *OrderDetail) amount(text, what string) (float64, error) {
	amount, currency, ok := parseAmount(text)
	if !ok {
		if isForeignAmount(text) {
			return 0, unsupported("order has amounts in an unknown foreign format")
		}
		return 0, unexpected("order has an unreadable " + what)
	}
	if o.Currency == "" {
		o.Currency = currency
	}
	if currency != "" && currency != o.Currency {
		return 0, unsupported("order mixes currencies")
	}
	return amount, nil
}

// label returns the row's label in lower case without footnote asterisks.
func (r labelsValues) label() string {
	if len(r.Labels) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimRight(r.Labels[0].String(), "*: "))
}

func (r labelsValues) value() string {
	if len(r.Values) == 0 {
		return ""
	}
	return r.Values[0].String()
}

// rowText returns the value of the first row with the given label.
func rowText(sections []dataSection, label string) string {
	for _, section := range sections {
		for _, row := range section.DataItems {
			if row.label() == label {
				return row.value()
			}
		}
	}
	return ""
}

// isForeignAmount reports whether text is a number with a currency mark other
// than the US dollar's, such as "1.234,56 €".
func isForeignAmount(text string) bool {
	text, _, _ = strings.Cut(text, "(")
	hasDigit := false
	mark := strings.Map(func(r rune) rune {
		hasDigit = hasDigit || unicode.IsDigit(r)
		if unicode.IsLetter(r) || (unicode.Is(unicode.Sc, r) && r != '$') {
			return r
		}
		return -1
	}, text)
	n := utf8.RuneCountInString(mark)
	return hasDigit && n > 0 && n <= 4 && mark != "US" && mark != "USD"
}

// parseAmount is parseMoney plus a leading minus sign and the word "Free",
// which has no currency.
func parseAmount(s string) (amount float64, currency string, ok bool) {
	if strings.EqualFold(s, "free") {
		return 0, "", true
	}
	for _, minus := range []string{"-", "−"} {
		if rest, found := strings.CutPrefix(s, minus); found {
			amount, currency, ok = parseMoney(strings.TrimSpace(rest))
			return -amount, currency, ok
		}
	}
	return parseMoney(s)
}

func roundCents(v float64) float64 { return math.Round(v*100) / 100 }

// sameAmount allows a difference of one cent for eBay's own rounding.
func sameAmount(a, b float64) bool { return math.Abs(math.Round(a*100)-math.Round(b*100)) <= 1 }
