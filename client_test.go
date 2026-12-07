package ebay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const secretValue = "fake-secret-cookie"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "cookies.json")
	if err := SaveCookies(path, []Cookie{{Name: "s", Value: secretValue, Domain: ".ebay.com", Path: "/"}}); err != nil {
		t.Fatal(err)
	}
	c, err := New(Options{CookieFile: path, BaseURL: srv.URL + "/", HTTPClient: srv.Client(), UserAgent: "test-agent"})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return testNow }
	c.pageDelay = 0
	return c
}

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func TestListOrdersParsesPage(t *testing.T) {
	body := fixture(t, "list_page.json")
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != listPath {
			t.Errorf("path = %s", r.URL.Path)
		}
		q := r.URL.Query()
		for k, want := range map[string]string{
			"modules": "ALL_TRANSACTIONS", "moduleId": "122164", "pg": "purchase",
			"mp": "purchase-module-v2", "type": "v2", "page": "3", "filter": "year_filter:LAST_YEAR",
		} {
			if q.Get(k) != want {
				t.Errorf("query %s = %q, want %q", k, q.Get(k), want)
			}
		}
		for k, want := range map[string]string{"Cookie": "s=" + secretValue, "User-Agent": "test-agent", "Accept-Language": "en-US,en;q=0.9"} {
			if r.Header.Get(k) != want {
				t.Errorf("header %s = %q, want %q", k, r.Header.Get(k), want)
			}
		}
		_, _ = w.Write(body)
	})
	got, err := c.ListOrders(context.Background(), ListOptions{Filter: FilterLastYear, Page: 3})
	if err != nil {
		t.Fatal(err)
	}
	want := ListPage{HasMore: true, Orders: []OrderSummary{
		{ID: "00-00000-00001", OrderDate: date(2031, 3, 9), Total: 1250.75, Currency: "USD", Seller: "example_seller_a", Status: "Delivered",
			Items: []SummaryItem{{"100000000001", "Example Widget, Blue", 1234.5}}},
		{ID: "00-00000-00002", OrderDate: date(2031, 3, 5), Total: 0, Currency: "USD", Seller: "example_seller_b", Status: "Refunded",
			Items: []SummaryItem{{"100000000002", "Example Gadget", 20}}},
		{ID: "00-00000-00003", OrderDate: date(2031, 2, 28), Total: 12.5, Currency: "USD", Seller: "example_seller_c", Status: "Canceled",
			Items: []SummaryItem{{"100000000003", "Example Cable", 5.25}, {"100000000004", "Example Adapter", 7.25}}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestListOrdersEmptyPage(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(fixture(t, "list_empty.json")) })
	got, err := c.ListOrders(context.Background(), ListOptions{})
	if err != nil || len(got.Orders) != 0 || got.HasMore {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestListOrdersRejectsBadFilter(t *testing.T) {
	c := newTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("request sent") })
	if _, err := c.ListOrders(context.Background(), ListOptions{Filter: "X&page=9"}); err == nil {
		t.Error("want error")
	}
}

func TestResponseErrors(t *testing.T) {
	redirect := func(loc string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusFound)
		}
	}
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	authJSON := string(fixture(t, "auth_required.json"))
	badDate := strings.ReplaceAll(string(fixture(t, "list_page.json")), "Mar 09, 2031", "soon")
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    error
	}{
		{"auth_required JSON", reply(200, authJSON), ErrAuthRequired},
		{"auth_required JSON with 403", reply(403, authJSON), ErrAuthRequired},
		{"401", reply(401, ""), ErrAuthRequired},
		{"isSignin false", reply(200, `{"isSignin":false,"modules":{}}`), ErrAuthRequired},
		{"signin redirect", redirect("https://signin.ebay.com/ws/eBayISAPI.dll?ru=https%3A%2F%2Fwww.ebay.com%2Fsplashui%2Fcaptcha"), ErrAuthRequired},
		{"relative signin redirect", redirect("/signin/?x=1"), ErrAuthRequired},
		{"captcha redirect", redirect("https://www.ebay.com/splashui/captcha?ru=https%3A%2F%2Fsignin.ebay.com"), ErrCaptcha},
		{"other bot check redirect", redirect("https://www.ebay.com/splashui/challenge"), ErrCaptcha},
		{"captcha page", reply(200, `<html><form action="/splashui/captcha"></form></html>`), ErrCaptcha},
		{"other bot check page", reply(200, `<html><a href="/splashui/challenge">x</a></html>`), ErrCaptcha},
		{"other bot check page with 400", reply(400, `<html><a href="/splashui/challenge">x</a></html>`), ErrCaptcha},
		{"captcha page with 403", reply(403, `<html><form action="/splashui/captcha"></form></html>`), ErrCaptcha},
		{"limitexceeded redirect", redirect("https://pages.ebay.com/limitexceeded.html"), ErrDailyLimit},
		{"429", reply(429, ""), ErrRateLimited},
		{"HTML instead of JSON", reply(200, "<html></html>"), ErrUnexpectedResponse},
		{"missing modules", reply(200, `{"isSignin":true}`), ErrUnexpectedResponse},
		{"missing isSignin", reply(200, `{"modules":{}}`), ErrUnexpectedResponse},
		{"missing orders module", reply(200, `{"isSignin":true,"modules":{}}`), ErrUnexpectedResponse},
		{"other modules only", reply(200, `{"isSignin":true,"modules":{"RIVER":[{"moduleLocator":"OTHER","data":{}}]}}`), ErrUnexpectedResponse},
		{"renamed item cards", reply(200, strings.ReplaceAll(string(fixture(t, "list_page.json")), `"itemCards"`, `"cards"`)), ErrUnexpectedResponse},
		{"renamed items", reply(200, strings.ReplaceAll(string(fixture(t, "list_page.json")), `"items"`, `"entries"`)), ErrUnexpectedResponse},
		{"order without item cards", reply(200, `{"isSignin":true,"modules":{"RIVER":[{"moduleLocator":"ALL_TRANSACTIONS","data":{"items":[{"_type":"PurchaseActivityCard"}]}}]}}`), ErrUnexpectedResponse},
		{"unreadable date", reply(200, badDate), ErrUnexpectedResponse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, tt.handler)
			err := c.HealthCheck(context.Background())
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if strings.Contains(err.Error(), secretValue) {
				t.Errorf("error leaks cookie: %v", err)
			}
		})
	}
	for name, h := range map[string]http.HandlerFunc{"500": reply(500, "private body"), "other redirect": redirect("https://www.ebay.com/elsewhere")} {
		t.Run(name, func(t *testing.T) {
			err := newTestClient(t, h).HealthCheck(context.Background())
			var apiErr *APIError
			if !errors.As(err, &apiErr) || strings.Contains(err.Error(), "private body") {
				t.Errorf("err = %v, want APIError without body", err)
			}
		})
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	requests := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Redirect(w, r, "/signin/", http.StatusFound)
	})
	_ = c.HealthCheck(context.Background())
	if requests != 1 {
		t.Errorf("requests = %d, want 1", requests)
	}
}

func TestHealthCheckOK(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(fixture(t, "list_empty.json")) })
	if err := c.HealthCheck(context.Background()); err != nil {
		t.Error(err)
	}
}

func TestCanceledContext(t *testing.T) {
	c := newTestClient(t, func(http.ResponseWriter, *http.Request) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.HealthCheck(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestNewMissingCookieFile(t *testing.T) {
	if _, err := New(Options{CookieFile: filepath.Join(t.TempDir(), "none.json")}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v", err)
	}
}

func TestCookieUpdatesArePersistedAndReused(t *testing.T) {
	var sent []string
	var logs bytes.Buffer
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("Cookie"))
		w.Header().Add("Set-Cookie", "s=rotated-fake; Domain=.ebay.com; Path=/; Secure")
		_, _ = w.Write(fixture(t, "list_empty.json"))
	})
	c.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for range 2 {
		if err := c.HealthCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"s=" + secretValue, "s=rotated-fake"}; !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %q, want %q", sent, want)
	}
	saved, err := LoadCookies(c.cookieFile)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Cookie{{Name: "s", Value: "rotated-fake", Domain: ".ebay.com", Path: "/", Secure: true}}; !reflect.DeepEqual(saved, want) {
		t.Errorf("saved %+v, want %+v", saved, want)
	}
	info, err := os.Stat(c.cookieFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
	if strings.Contains(logs.String(), secretValue) || strings.Contains(logs.String(), "rotated-fake") {
		t.Error("logs leak cookie values")
	}
}

// A sign-in saved by another process while a request is in flight replaces the
// client's session, and the old session's updates are dropped.
func TestNewSignInIsNotOverwritten(t *testing.T) {
	signIn := []Cookie{{Name: "s", Value: "new-fake", Domain: ".ebay.com", Path: "/"}}
	var c *Client
	var sent []string
	c = newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("Cookie"))
		if len(sent) == 1 {
			if err := SaveCookies(c.cookieFile, signIn); err != nil {
				t.Error(err)
			}
			w.Header().Add("Set-Cookie", "s=old-rotated; Domain=.ebay.com; Path=/")
		}
		_, _ = w.Write(fixture(t, "list_empty.json"))
	})
	for range 2 {
		if err := c.HealthCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 2 || sent[1] != "s=new-fake" {
		t.Errorf("second request did not use the new sign-in")
	}
	if saved, err := LoadCookies(c.cookieFile); err != nil || !reflect.DeepEqual(saved, signIn) {
		t.Errorf("saved %+v, %v; want the new sign-in", saved, err)
	}
}

// Responses to requests sent before the new sign-in was adopted are also old.
func TestLateUpdatesOfReplacedSessionAreDropped(t *testing.T) {
	c := newTestClient(t, func(http.ResponseWriter, *http.Request) {})
	signIn := []Cookie{{Name: "s", Value: "new-fake", Domain: ".ebay.com", Path: "/"}}
	if err := SaveCookies(c.cookieFile, signIn); err != nil {
		t.Fatal(err)
	}
	old := []*http.Cookie{{Name: "s", Value: "old-rotated", Domain: ".ebay.com", Path: "/"}}
	session := c.session
	for range 2 {
		c.saveCookieUpdates(old, wwwHost, listPath, session)
	}
	if saved, err := LoadCookies(c.cookieFile); err != nil || !reflect.DeepEqual(saved, signIn) {
		t.Errorf("saved %+v, %v; want the new sign-in", saved, err)
	}
}

func TestDeletedCookieFileIsNotRecreated(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Set-Cookie", "s=rotated-fake; Domain=.ebay.com; Path=/")
		_, _ = w.Write(fixture(t, "list_empty.json"))
	})
	if err := os.Remove(c.cookieFile); err != nil {
		t.Fatal(err)
	}
	if err := c.HealthCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.cookieFile); !os.IsNotExist(err) {
		t.Errorf("cookie file exists again: %v", err)
	}
}

func TestSignedOutResponseKeepsSavedCookies(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Set-Cookie", "s=; Domain=.ebay.com; Path=/; Max-Age=0")
		_, _ = w.Write([]byte(`{"isSignin":false,"modules":{}}`))
	})
	if err := c.HealthCheck(context.Background()); !errors.Is(err, ErrAuthRequired) {
		t.Fatal(err)
	}
	saved, err := LoadCookies(c.cookieFile)
	if err != nil || len(saved) != 1 || saved[0].Value != secretValue {
		t.Errorf("saved cookies changed: %v, %v", len(saved), err)
	}
}

// listJSON renders a synthetic page with one order per date.
func listJSON(t *testing.T, hasNext bool, orders ...OrderSummary) []byte {
	t.Helper()
	text := func(s string) map[string]any { return map[string]any{"textSpans": []any{map[string]any{"text": s}}} }
	items := []any{}
	for _, o := range orders {
		items = append(items, map[string]any{
			"itemCards": []any{map[string]any{"listingId": "1" + o.ID, "title": text("Example"), "__myb": map[string]any{"orderId": o.ID}}},
			"secondaryMessage": []any{
				text("Order date:"), text(o.OrderDate.Format("Jan 02, 2006")), text("Order total:"), text("US $1.00"),
			},
		})
	}
	next := map[string]any{}
	if hasNext {
		next["action"] = map[string]any{"URL": "https://www.ebay.com/example"}
	}
	data, err := json.Marshal(map[string]any{"isSignin": true, "modules": map[string]any{
		"RIVER": []any{map[string]any{"moduleLocator": "ALL_TRANSACTIONS", "data": map[string]any{"items": items, "pagination": map[string]any{"next": next}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestHasMoreOnFullPageWithoutPagination(t *testing.T) {
	var orders []OrderSummary
	for i := range listPageSize {
		orders = append(orders, OrderSummary{ID: fmt.Sprintf("00-00000-%05d", i), OrderDate: date(2031, 3, 1)})
	}
	for n, want := range map[int]bool{listPageSize: true, listPageSize - 1: false} {
		page, err := parseListPage(listJSON(t, false, orders[:n]...))
		if err != nil || page.HasMore != want {
			t.Errorf("%d orders: HasMore = %v, %v", n, page.HasMore, err)
		}
	}
}

func TestListRange(t *testing.T) {
	order := func(id string, d time.Time) OrderSummary { return OrderSummary{ID: id, OrderDate: d} }
	a, b := order("A", date(2031, 3, 9)), order("B", date(2031, 3, 1))
	cc, d := order("C", date(2031, 2, 1)), order("D", date(2030, 12, 31))
	e, f := order("E", date(2030, 6, 1)), order("F", date(2030, 1, 1))
	pages := map[string][][]OrderSummary{
		FilterLast60Days:  {{a, b}, {b, cc}, {cc}},
		FilterCurrentYear: {{a, b}, {b, cc}},
		FilterLastYear:    {{d}, {e}, {f}},
	}
	tests := []struct {
		name         string
		start, end   time.Time
		repeatLast   bool
		wantIDs      string
		wantRequests []string
	}{
		{"stops once older than start", date(2031, 3, 5), date(2031, 3, 10), false, "A", []string{"LAST_60_DAYS 1"}},
		{"pages and dedupes; bounds inclusive", date(2031, 2, 1), date(2031, 3, 1), false, "BC", []string{"LAST_60_DAYS 1", "LAST_60_DAYS 2", "LAST_60_DAYS 3"}},
		{"spans years", date(2030, 7, 1), date(2031, 3, 10), false, "ABCD", []string{"CURRENT_YEAR 1", "CURRENT_YEAR 2", "CURRENT_YEAR 3", "LAST_YEAR 1", "LAST_YEAR 2"}},
		{"runs to an empty page", date(2030, 1, 1), date(2030, 6, 1), false, "EF", []string{"LAST_YEAR 1", "LAST_YEAR 2", "LAST_YEAR 3", "LAST_YEAR 4"}},
		{"repeated last page ends the walk", date(2030, 1, 1), date(2030, 6, 1), true, "EF", []string{"LAST_YEAR 1", "LAST_YEAR 2", "LAST_YEAR 3", "LAST_YEAR 4"}},
		{"time of day ignored", time.Date(2031, 3, 9, 23, 0, 0, 0, time.UTC), time.Date(2031, 3, 9, 23, 30, 0, 0, time.UTC), false, "A", []string{"LAST_60_DAYS 1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests []string
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				filter := strings.TrimPrefix(r.URL.Query().Get("filter"), "year_filter:")
				var n int
				_, _ = fmt.Sscan(r.URL.Query().Get("page"), &n)
				requests = append(requests, fmt.Sprintf("%s %d", filter, n))
				all := pages[filter]
				if tt.repeatLast {
					n = min(n, len(all))
				}
				if n > len(all) {
					_, _ = w.Write(listJSON(t, false))
					return
				}
				_, _ = w.Write(listJSON(t, true, all[n-1]...))
			})
			got, err := c.ListRange(context.Background(), tt.start, tt.end)
			if err != nil {
				t.Fatal(err)
			}
			ids := ""
			for _, o := range got {
				ids += o.ID
			}
			if ids != tt.wantIDs || !reflect.DeepEqual(requests, tt.wantRequests) {
				t.Errorf("ids %s want %s\nrequests %v\nwant     %v", ids, tt.wantIDs, requests, tt.wantRequests)
			}
		})
	}
}

func TestListRangeErrors(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
	if _, err := c.ListRange(context.Background(), date(2031, 3, 2), date(2031, 3, 1)); err == nil {
		t.Error("reversed range: want error")
	}
	if _, err := c.ListRange(context.Background(), date(2031, 3, 1), date(2031, 3, 2)); !errors.Is(err, ErrRateLimited) {
		t.Errorf("err = %v", err)
	}
}

func TestFiltersFor(t *testing.T) {
	tests := []struct {
		name             string
		now, first, last time.Time
		want             string
	}{
		{"59 days back", testNow, date(2031, 1, 10), date(2031, 3, 10), "LAST_60_DAYS"},
		{"60 days back", testNow, date(2031, 1, 9), date(2031, 3, 10), "CURRENT_YEAR"},
		{"future end", testNow, date(2031, 1, 1), date(2032, 1, 1), "CURRENT_YEAR"},
		{"old year only", testNow, date(2029, 1, 1), date(2029, 12, 31), "TWO_YEARS_AGO"},
		{"oldest supported year", testNow, date(2020, 1, 1), date(2022, 12, 31), "NINE_YEARS_AGO"},
		{"new year in UTC, still old year at eBay", time.Date(2032, 1, 1, 3, 0, 0, 0, time.UTC), date(2031, 6, 1), date(2032, 1, 1), "CURRENT_YEAR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{now: func() time.Time { return tt.now }, logger: slog.New(slog.DiscardHandler)}
			if got := strings.Join(c.filtersFor(tt.first, tt.last), ","); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestParseMoney(t *testing.T) {
	tests := []struct {
		in       string
		amount   float64
		currency string
		ok       bool
	}{
		{"US $98.76", 98.76, "USD", true},
		{"US $0.00", 0, "USD", true},
		{"US $1,234,567.89(note)", 1234567.89, "USD", true},
		{"$5", 5, "USD", true},
		{"C $10.50", 10.5, "CAD", true},
		{"AU $10.50", 10.5, "AUD", true},
		{"GBP 7.00", 7, "GBP", true},
		{"£7.00", 7, "GBP", true},
		{"HK $1,250.75", 1250.75, "HKD", true},
		{"NZ $10.50", 10.5, "NZD", true},
		{"S $10.50", 10.5, "SGD", true},
		{"MX $10.50", 10.5, "MXN", true},
		{"EUR 1.234,56", 0, "", false},
		{"12.00", 0, "", false},
		{"", 0, "", false},
	}
	for _, tt := range tests {
		amount, currency, ok := parseMoney(tt.in)
		if amount != tt.amount || currency != tt.currency || ok != tt.ok {
			t.Errorf("parseMoney(%q) = %v %q %v", tt.in, amount, currency, ok)
		}
	}
}

// An unknown entry, such as a notice that there are no purchases, is no error.
func TestUnknownEntryWithoutOrdersIsEmptyPage(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"isSignin":true,"modules":{"RIVER":[{"moduleLocator":"ALL_TRANSACTIONS","data":{"items":[{"_type":"EmptyNotice"}]}}]}}`))
	})
	page, err := c.ListOrders(context.Background(), ListOptions{})
	if err != nil || len(page.Orders) != 0 {
		t.Errorf("got %d orders, %v; want an empty page", len(page.Orders), err)
	}
}

// One odd total must not make the rest of the purchase history unreadable.
func TestUnreadableListTotalIsLeftEmpty(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.ReplaceAll(string(fixture(t, "list_page.json")), "US $1,250.75", "1.250,75 €")))
	})
	page, err := c.ListOrders(context.Background(), ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Orders) != 3 || page.Orders[0].Total != 0 || page.Orders[0].Currency != "" || page.Orders[2].Total != 12.5 {
		t.Errorf("got %+v", page.Orders)
	}
}

// A fully refunded order can show only its refund date in the list. eBay shows
// such a card in older years. It is left out instead of failing the page.
func TestRefundOnlyCardIsLeftOut(t *testing.T) {
	body := string(fixture(t, "list_page.json"))
	first := strings.Index(body, `"Order date:"`)
	second := first + 1 + strings.Index(body[first+1:], `"Order date:"`)
	refundOnly := body[:second] + `"Refund date:"` + body[second+len(`"Order date:"`):]
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(refundOnly)) })
	page, err := c.ListOrders(context.Background(), ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, o := range page.Orders {
		ids = append(ids, o.ID)
	}
	if !reflect.DeepEqual(ids, []string{"00-00000-00001", "00-00000-00003"}) || !page.HasMore {
		t.Errorf("got ids %v, HasMore %v", ids, page.HasMore)
	}

	// A page of nothing but such cards is not an error either.
	allRefundOnly := strings.ReplaceAll(body, `"Order date:"`, `"Refund date:"`)
	c = newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(allRefundOnly)) })
	page, err = c.ListOrders(context.Background(), ListOptions{})
	if err != nil || len(page.Orders) != 0 {
		t.Errorf("got %+v, %v", page, err)
	}

	// A card with neither date is still an error.
	noDate := strings.ReplaceAll(body, `"Order date:"`, `"Some date:"`)
	c = newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(noDate)) })
	if _, err = c.ListOrders(context.Background(), ListOptions{}); !errors.Is(err, ErrUnexpectedResponse) {
		t.Errorf("err = %v, want ErrUnexpectedResponse", err)
	}
}
