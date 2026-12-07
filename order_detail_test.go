package ebay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// getOrder serves body for every request and asks for the order id.
func getOrder(t *testing.T, id string, status int, body []byte) (OrderDetail, error) {
	t.Helper()
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write(body)
	})
	c.orderBaseURL = c.baseURL
	return c.GetOrder(context.Background(), id)
}

func TestGetOrderRequest(t *testing.T) {
	var logs bytes.Buffer
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ord/show" || r.URL.RawQuery != "orderId=00-00000-00001" {
			t.Errorf("url = %s", r.URL)
		}
		if got := r.Header.Get("Cookie"); got != "s="+secretValue {
			t.Errorf("cookie = %q", got)
		}
		_, _ = w.Write(fixture(t, "order_discount.html"))
	})
	c.orderBaseURL, c.baseURL = c.baseURL, "http://unused.invalid"
	c.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	got, err := c.GetOrder(context.Background(), "00-00000-00001")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String()+fmt.Sprintf("%+v", got), "EXAMPLE-ADDRESS") {
		t.Error("delivery address was read")
	}
}

func TestGetOrderParses(t *testing.T) {
	tests := []struct {
		file    string
		want    OrderDetail
		charged float64
	}{
		{"order_discount.html", OrderDetail{
			ID: "00-00000-00001", PlacedAt: time.Date(2031, 3, 9, 22, 15, 0, 0, time.UTC), Seller: "example_seller_a",
			Items:         []LineItem{{"100000000001", "Example Widget & <Case>", 1, 1200, 1200, "Open box"}},
			ItemsSubtotal: 1200, Discount: 120, Tax: 87.5, OrderTotal: 1167.5, Currency: "USD",
			PaymentMethod: "Credit Card", PaidOn: date(2031, 3, 9),
		}, 1167.5},
		{"order_quantity.html", OrderDetail{
			ID: "00-00000-00002", PlacedAt: time.Date(2031, 2, 2, 9, 5, 0, 0, time.UTC), Seller: "example_seller_b",
			Items:         []LineItem{{"100000000002", "Example Gadget", 3, 20, 60, "New"}},
			ItemsSubtotal: 60, Shipping: 4.5, Tax: 4.5, OrderTotal: 69, Currency: "USD",
			PaymentMethod: "Credit Card", PaidOn: date(2031, 2, 3),
		}, 69},
		{"order_refunded.html", OrderDetail{
			ID: "00-00000-00003", PlacedAt: time.Date(2031, 1, 5, 12, 30, 0, 0, time.UTC), Seller: "example_seller_c",
			Items:         []LineItem{{"100000000003", "Example Returned Thing", 1, 80, 80, "Used"}},
			ItemsSubtotal: 80, Shipping: 12, Tax: 8, AmountPaid: 100, TotalRefunded: 100, Currency: "USD",
			PaymentMethod: "Credit Card", PaidOn: date(2031, 1, 5),
			Status: "You got a refund! A total of $100.00 was sent on Jan 20, 2031",
		}, 100},
		{"order_two_items.html", OrderDetail{
			ID: "00-00000-00004", PlacedAt: time.Date(2030, 12, 31, 23, 59, 0, 0, time.UTC), Seller: "example_seller_d",
			Items: []LineItem{
				{"100000000004", "Example Cable", 2, 6, 12, "Brand new"},
				{"100000000005", "Example Adapter", 1, 20, 20, "Excellent - Refurbished"},
			},
			ItemsSubtotal: 32, Shipping: 2, Tax: 2.2, OrderTotal: 36.2, Currency: "USD",
			PaymentMethod: "Credit Card", PaidOn: date(2031, 1, 1),
		}, 36.2},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			got, err := getOrder(t, tt.want.ID, 200, fixture(t, tt.file))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
			if got.Charged() != tt.charged {
				t.Errorf("Charged() = %v, want %v", got.Charged(), tt.charged)
			}
		})
	}
}

// edit applies old/new replacement pairs to a fixture, each of which must match.
func edit(t *testing.T, file string, pairs ...string) []byte {
	t.Helper()
	s := string(fixture(t, file))
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			t.Fatalf("%s does not contain %q", file, pairs[i])
		}
		s = strings.ReplaceAll(s, pairs[i], pairs[i+1])
	}
	return []byte(s)
}

func TestGetOrderVariants(t *testing.T) {
	const qty, two, disc, refunded = "order_quantity.html", "order_two_items.html", "order_discount.html", "order_refunded.html"
	tests := []struct {
		name  string
		id    string
		body  []byte
		check func(OrderDetail) bool
	}{
		{"price is per unit", "00-00000-00004", edit(t, two, `"$12.00"`, `"$6.00"`),
			func(o OrderDetail) bool { return o.Items[0].UnitPrice == 6 && o.Items[0].LineTotal == 12 }},
		{"explicit unit price text", "00-00000-00002", edit(t, qty, "Color: Example Blue", "Unit price $20.00"),
			func(o OrderDetail) bool { return o.Items[0].UnitPrice == 20 && o.Items[0].LineTotal == 60 }},
		{"same listing bought twice", "00-00000-00004", edit(t, two, "100000000005", "100000000004"),
			func(o OrderDetail) bool { return len(o.Items) == 2 }},
		{"no tax row when balanced", "00-00000-00001", edit(t, disc, `"Tax*"`, `"Note"`, "$87.50", "$0.00", "$1,167.50", "$1,080.00"),
			func(o OrderDetail) bool { return o.Tax == 0 && o.OrderTotal == 1080 }},
		{"shipping discount", "00-00000-00001", edit(t, disc, "Item discount", "Shipping discount", `"Free"`, `"$130.00"`, "$1,167.50", "$1,297.50"),
			func(o OrderDetail) bool { return o.Shipping == 10 && o.Discount == 0 && o.Charged() == 1297.5 }},
		{"shipping discount above shipping", "00-00000-00001", edit(t, disc, "Item discount", "Shipping discount", `"Free"`, `"$100.00"`, "$1,167.50", "$1,267.50"),
			func(o OrderDetail) bool { return o.Shipping == 0 && o.Discount == 20 && o.Charged() == 1267.5 }},
		{"foreign currency", "00-00000-00002", edit(t, qty, `"text": "$`, `"text": "C $`),
			func(o OrderDetail) bool { return o.Currency == "CAD" && o.Charged() == 69 }},
		{"US prefix", "00-00000-00002", edit(t, qty, `"text": "$`, `"text": "US $`),
			func(o OrderDetail) bool { return o.Currency == "USD" && o.Charged() == 69 }},
		{"canceled without payment", "00-00000-00003", edit(t, refunded, "Amount paid", "Note", "Total refunded**", "Other note", "You got a refund! A total of ", "This order was canceled. "),
			func(o OrderDetail) bool { return o.Canceled && o.Charged() == 0 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := getOrder(t, tt.id, 200, tt.body)
			if err != nil {
				t.Fatal(err)
			}
			if !tt.check(got) {
				t.Errorf("got %+v", got)
			}
		})
	}
}

func TestGetOrderErrors(t *testing.T) {
	const id, qty = "00-00000-00002", "order_quantity.html"
	tests := []struct {
		name   string
		status int
		body   []byte
		want   error
	}{
		{"captcha page", 200, fixture(t, "captcha.html"), ErrCaptcha},
		{"other bot check page", 200, []byte(`<html><form action="/splashui/challenge"></form></html>`), ErrCaptcha},
		{"sign-in page", 200, fixture(t, "signin.html"), ErrAuthRequired},
		{"auth_required JSON", 200, fixture(t, "auth_required.json"), ErrAuthRequired},
		{"limit page", 200, []byte(`<html><a href="https://pages.ebay.com/limitexceeded.html">x</a></html>`), ErrDailyLimit},
		{"429", 429, nil, ErrRateLimited},
		{"404", 404, nil, ErrOrderNotFound},
		{"not-found page", 200, fixture(t, "order_not_found.html"), ErrOrderNotFound},
		{"malformed state", 200, fixture(t, "order_malformed.html"), ErrUnexpectedResponse},
		{"no state, signin link only", 200, []byte(`<html><a href="https://signin.ebay.com/">Sign in</a></html>`), ErrUnexpectedResponse},
		{"no modules", 200, []byte(`<script>window.__APP_INITIAL_STATE__ = {};</script>`), ErrUnexpectedResponse},
		{"unknown modules", 200, []byte(`<script>window.__APP_INITIAL_STATE__ = {"modules":{"x":{}}};</script>`), ErrUnexpectedResponse},
		{"another order", 200, fixture(t, "order_two_items.html"), ErrUnexpectedResponse},
		{"unreadable time", 200, edit(t, qty, "Feb 2, 2031 at 9:05 AM", "recently"), ErrUnexpectedResponse},
		{"missing items subtotal", 200, edit(t, qty, `"3 items"`, `"Things"`), ErrUnexpectedResponse},
		{"missing order total", 200, edit(t, qty, `"Order total"`, `"Sum"`), ErrUnexpectedResponse},
		{"unreadable order total", 200, edit(t, qty, `"$69.00"`, `"TBD"`), ErrUnexpectedResponse},
		{"unreadable shipping", 200, edit(t, qty, `"$4.50"`, `"Calculated"`), ErrUnexpectedResponse},
		{"missing tax", 200, edit(t, qty, `"Tax*"`, `" "`, `"$69.00"`, `"$70.00"`), ErrUnexpectedResponse},
		{"renamed tax", 200, edit(t, qty, `"Tax*"`, `"Estimated taxes"`), ErrUnexpectedResponse},
		{"renamed shipping", 200, edit(t, qty, `"Shipping"`, `"Shipping cost"`), ErrUnexpectedResponse},
		{"unknown fee without tax", 200, edit(t, qty, `"Tax*"`, `"Import charges"`), ErrUnsupportedOrder},
		{"unknown credit", 200, edit(t, qty, `"$69.00"`, `"$60.00"`), ErrUnsupportedOrder},
		{"unknown credit without tax", 200, edit(t, qty, `"Tax*"`, `"Mystery"`, `"$69.00"`, `"$50.00"`), ErrUnsupportedOrder},
		{"unknown fee", 200, edit(t, qty, `"$69.00"`, `"$75.00"`), ErrUnsupportedOrder},
		{"unreadable foreign amounts", 200, edit(t, qty, `"text": "$`, `"text": "zł `), ErrUnsupportedOrder},
		{"foreign decimal comma", 200, edit(t, qty, `"$60.00"`, `"60,00 €"`, `"$69.00"`, `"69,00 €"`, `"$4.50"`, `"4,50 €"`), ErrUnsupportedOrder},
		{"unknown fee and credit without tax", 200, edit(t, qty, `"Tax*"`, `"Import charges"`, `"$69.00"`, `"$67.00"`,
			`"paymentLineItems": [`, `"paymentLineItems": [{"dataItems":[{"labels":[{"textSpans":[{"text":"Gift card"}]}],"values":[{"textSpans":[{"text":"-$2.00"}]}]}]},`), ErrUnsupportedOrder},
		{"dollars with a plus sign", 200, edit(t, qty, `"$4.50"`, `"+$4.50"`), ErrUnexpectedResponse},
		{"not-found page that mentions a bot check", 404, []byte(`<html><a href="/splashui/help">x</a></html>`), ErrOrderNotFound},
		{"unreadable dollars", 200, edit(t, qty, `"$69.00"`, `"$69,0.0"`), ErrUnexpectedResponse},
		{"unreadable item price", 200, edit(t, qty, `"$60.00"`, `"--"`), ErrUnexpectedResponse},
		{"unreadable quantity", 200, edit(t, qty, "Quantity 3", "Quantity many"), ErrUnexpectedResponse},
		{"zero quantity", 200, edit(t, qty, "Quantity 3", "Quantity 0"), ErrUnexpectedResponse},
		{"no items", 200, edit(t, qty, "Example Gadget", " "), ErrUnexpectedResponse},
		{"items do not match subtotal", 200, edit(t, "order_two_items.html", "00-00000-00004", id, `"$20.00"`, `"$19.00"`), ErrUnsupportedOrder},
		{"mixed currencies", 200, edit(t, qty, `"$4.50"`, `"C $4.50"`), ErrUnsupportedOrder},
		{"refunded without amount paid", 200, edit(t, "order_refunded.html", "00-00000-00003", id, "Amount paid", "Note"), ErrUnsupportedOrder},
		{"canceled and refunded without amount paid", 200, edit(t, "order_refunded.html", "00-00000-00003", id, "Amount paid", "Note", "You got a refund!", "This order was canceled."), ErrUnsupportedOrder},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := getOrder(t, id, tt.status, tt.body)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if !reflect.DeepEqual(got, OrderDetail{}) {
				t.Errorf("order returned with error: %+v", got)
			}
			if strings.Contains(err.Error(), secretValue) || strings.Contains(err.Error(), "PRIVATE-CONTENT") {
				t.Errorf("error leaks content: %v", err)
			}
		})
	}
}

func TestGetOrderRejectsBadID(t *testing.T) {
	c := newTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("request sent") })
	c.orderBaseURL = c.baseURL
	for _, id := range []string{"", "1&x=2", "../x"} {
		if _, err := c.GetOrder(context.Background(), id); err == nil {
			t.Errorf("GetOrder(%q): want error", id)
		}
	}
}

func TestParseAmount(t *testing.T) {
	tests := []struct {
		in       string
		amount   float64
		currency string
		ok       bool
	}{
		{"$1,234.56", 1234.56, "USD", true},
		{"-$10.00", -10, "USD", true},
		{"−US $10.00", -10, "USD", true},
		{"US $5.00", 5, "USD", true},
		{"Free", 0, "", true},
		{"$7.89 (1 item)", 7.89, "USD", true},
		{"Freeway", 0, "", false},
		{"-", 0, "", false},
		{"", 0, "", false},
	}
	for _, tt := range tests {
		amount, currency, ok := parseAmount(tt.in)
		if amount != tt.amount || currency != tt.currency || ok != tt.ok {
			t.Errorf("parseAmount(%q) = %v %q %v", tt.in, amount, currency, ok)
		}
	}
}
