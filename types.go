package ebay

import (
	"strings"
	"time"
)

// Filter words accepted by ListOptions.Filter.
const (
	FilterLast60Days  = "LAST_60_DAYS"
	FilterCurrentYear = "CURRENT_YEAR"
	FilterLastYear    = "LAST_YEAR"
)

// ListOptions selects one page of the purchase history.
type ListOptions struct {
	// Filter is a year filter word such as LAST_60_DAYS, CURRENT_YEAR,
	// LAST_YEAR or TWO_YEARS_AGO. Empty uses eBay's default, CURRENT_YEAR.
	Filter string
	// Page is the 1-based page number. Zero means page 1.
	Page int
}

// ListPage is one page of the purchase history, newest order first.
type ListPage struct {
	Orders  []OrderSummary
	HasMore bool
}

// OrderSummary is what the purchase history shows for one order.
type OrderSummary struct {
	ID string
	// OrderDate is a calendar date, stored as midnight UTC.
	OrderDate time.Time
	// Total is the order total shown in the list. eBay shows 0 once an order is
	// fully refunded or canceled; the original charge is only on the order's
	// detail page. If the total cannot be read, Total is 0 and Currency is empty.
	Total    float64
	Currency string
	Seller   string
	// Status is eBay's own wording, e.g. "Delivered", "Refunded", "Canceled".
	Status string
	Items  []SummaryItem
}

// Canceled reports whether Status says that the whole order was canceled. Other
// statuses, such as "Cancellation requested", may belong to a charged order.
func (o OrderSummary) Canceled() bool {
	switch strings.ToLower(strings.TrimSpace(o.Status)) {
	case "canceled", "cancelled", "order canceled", "order cancelled":
		return true
	default:
		return false
	}
}

// SummaryItem is one purchased listing within an order.
type SummaryItem struct {
	ListingID string
	Title     string
	Price     float64
}

// OrderDetail is what an order's own page shows. Amounts are in Currency and
// are never negative. The delivery address is deliberately not read.
type OrderDetail struct {
	ID string
	// PlacedAt is the wall-clock time shown on the page, stored as UTC. The page
	// names no time zone, so only the calendar date is reliable.
	PlacedAt time.Time
	Seller   string
	// Items holds each purchased item once. The line totals add up to
	// ItemsSubtotal.
	Items []LineItem

	ItemsSubtotal float64
	Discount      float64
	Shipping      float64 // net of shipping discounts
	Tax           float64
	// OrderTotal is net of refunds, so it is 0 for a fully refunded order.
	OrderTotal float64
	// AmountPaid is the original charge. eBay shows it only on refunded orders;
	// otherwise it is 0. Use Charged to get the charge in either case.
	AmountPaid    float64
	TotalRefunded float64
	// Currency is an ISO code such as "USD". Callers that support only one
	// currency must check it.
	Currency string

	// PaymentMethod is eBay's wording, e.g. "Credit Card". Empty if not shown.
	PaymentMethod string
	// PaidOn is a calendar date, stored as midnight UTC. Zero if not shown.
	PaidOn time.Time
	// Status is the banner at the top of the page, such as a refund notice.
	// Most orders have none.
	Status string
	// Canceled reports whether the banner says that the order was canceled.
	Canceled bool
}

// Charged returns the amount originally charged, before any refund.
func (o OrderDetail) Charged() float64 {
	if o.AmountPaid > 0 {
		return o.AmountPaid
	}
	return o.OrderTotal
}

// LineItem is one purchased item within an order.
type LineItem struct {
	ListingID string
	Title     string
	Quantity  int
	// UnitPrice is LineTotal divided by Quantity, rounded to cents, unless the
	// page states a unit price.
	UnitPrice float64
	// LineTotal is the price for the whole quantity, before order discounts.
	LineTotal float64
	// Condition is eBay's wording, e.g. "Open box". Empty if not recognized.
	Condition string
}
