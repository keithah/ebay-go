// Package ebay is a Go client for a buyer's own eBay purchase history. It
// calls the endpoints that eBay's "Purchases" page itself uses and
// authenticates by replaying cookies saved from a signed-in browser.
//
// The endpoints are unofficial and can change without notice; a change in
// response shape surfaces as ErrUnexpectedResponse.
package ebay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Configurable defaults.
const (
	DefaultBaseURL      = "https://www.ebay.com"
	DefaultOrderBaseURL = "https://order.ebay.com"
	DefaultUserAgent    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"

	defaultTimeout   = 30 * time.Second
	defaultPageDelay = 500 * time.Millisecond
	maxBodyBytes     = 32 << 20

	// Cookies are matched against eBay's real hosts even when a base URL is
	// overridden, so tests exercise the same cookie rules as production.
	wwwHost = "www.ebay.com"
)

// Options configures New. Every field is optional.
type Options struct {
	// CookieFile is the saved cookie file. Empty means DefaultCookiePath().
	// Cookie updates sent by eBay are written back to it.
	CookieFile string

	// HTTPClient supplies the transport and timeout. It is copied; redirects
	// and the cookie jar are always handled by this package.
	HTTPClient *http.Client

	// UserAgent overrides DefaultUserAgent.
	UserAgent string

	// Logger receives diagnostics. Nil discards them.
	Logger *slog.Logger

	// BaseURL and OrderBaseURL override the purchase-list and order-detail
	// hosts. They exist for tests: eBay cookies are sent to these URLs.
	BaseURL      string
	OrderBaseURL string
}

// Client reads a buyer's purchase history. It is safe for concurrent use.
type Client struct {
	baseURL      string
	orderBaseURL string
	http         *http.Client
	userAgent    string
	logger       *slog.Logger
	cookieFile   string
	now          func() time.Time
	pageDelay    time.Duration

	mu      sync.Mutex
	cookies []Cookie
	onFile  []Cookie // the cookie file's content when last read or written
	session int      // counts sign-ins adopted from the cookie file
}

// New loads the cookie file and returns a ready client. It makes no requests;
// use HealthCheck to verify the session.
func New(opts Options) (*Client, error) {
	path := opts.CookieFile
	if path == "" {
		p, err := DefaultCookiePath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	cookies, err := LoadCookies(path)
	if err != nil {
		return nil, err
	}

	httpClient := http.Client{Timeout: defaultTimeout}
	if opts.HTTPClient != nil {
		httpClient = *opts.HTTPClient
	}
	httpClient.Jar = nil
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	c := &Client{
		baseURL:      DefaultBaseURL,
		orderBaseURL: DefaultOrderBaseURL,
		http:         &httpClient,
		userAgent:    DefaultUserAgent,
		logger:       slog.New(slog.DiscardHandler),
		cookieFile:   path,
		now:          time.Now,
		pageDelay:    defaultPageDelay,
		cookies:      cookies,
		onFile:       cookies,
	}
	if opts.UserAgent != "" {
		c.userAgent = opts.UserAgent
	}
	if opts.Logger != nil {
		c.logger = opts.Logger
	}
	if opts.BaseURL != "" {
		c.baseURL = strings.TrimRight(opts.BaseURL, "/")
	}
	if opts.OrderBaseURL != "" {
		c.orderBaseURL = strings.TrimRight(opts.OrderBaseURL, "/")
	}
	return c, nil
}

// HealthCheck verifies that the saved session is signed in by loading the
// first page of the purchase history.
func (c *Client) HealthCheck(ctx context.Context) error {
	_, err := c.ListOrders(ctx, ListOptions{})
	return err
}

// get fetches baseURL+path and hands a successful body to parse. cookieHost is
// the eBay host whose cookies apply. Cookie updates are saved unless the
// response says the session is signed out: such a response clears the session
// cookies, and one bad answer should not destroy the saved sign-in.
func (c *Client) get(ctx context.Context, baseURL, cookieHost, path, rawQuery, accept string, parse func([]byte) error) error {
	target := baseURL + path
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	c.mu.Lock()
	cookies := cookieHeader(c.cookies, cookieHost, path, c.now())
	session := c.session
	c.mu.Unlock()
	if cookies != "" {
		req.Header.Set("Cookie", cookies)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// Drop url.Error's copy of the full URL.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("request %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return fmt.Errorf("read response from %s: %w", path, err)
	}
	c.logger.Debug("eBay response", "path", path, "status", resp.StatusCode, "bytes", len(body))

	err = classifyResponse(resp, body)
	if err == nil {
		err = parse(body)
	}
	if !errors.Is(err, ErrAuthRequired) {
		c.saveCookieUpdates(resp.Cookies(), cookieHost, path, session)
	}
	return err
}

// classifyResponse maps everything other than a usable 200 to an error.
func classifyResponse(resp *http.Response, body []byte) error {
	if resp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return classifyRedirect(resp)
	}
	if isAuthRequiredJSON(body) || resp.StatusCode == http.StatusUnauthorized {
		return ErrAuthRequired
	}
	if resp.StatusCode != http.StatusOK {
		// An ordinary not-found page may link to another page under botCheckPath.
		if resp.StatusCode != http.StatusNotFound && bytes.Contains(body, []byte(botCheckPath)) {
			return ErrCaptcha
		}
		return &APIError{StatusCode: resp.StatusCode}
	}
	return nil
}

// botCheckPath is the start of the path of eBay's CAPTCHA and similar pages.
const botCheckPath = "/splashui/"

// classifyRedirect looks only at the target's host and path. The query often
// carries a return URL that names other eBay pages.
func classifyRedirect(resp *http.Response) error {
	loc, err := resp.Location()
	if err != nil {
		return &APIError{StatusCode: resp.StatusCode}
	}
	host, path := strings.ToLower(loc.Hostname()), strings.ToLower(loc.Path)
	switch {
	case strings.HasPrefix(path, botCheckPath):
		return ErrCaptcha
	case strings.HasPrefix(path, "/limitexceeded"):
		return ErrDailyLimit
	case host == "signin.ebay.com", strings.HasPrefix(path, "/signin"):
		return ErrAuthRequired
	}
	return &APIError{StatusCode: resp.StatusCode}
}

func isAuthRequiredJSON(body []byte) bool {
	if !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		return false
	}
	var e struct {
		Error any `json:"error"`
	}
	return json.Unmarshal(body, &e) == nil && e.Error == "auth_required"
}

// saveCookieUpdates merges Set-Cookie headers into memory and the cookie file.
// session is the client's session when the request was sent. If another process
// has changed the file since, for example with a new sign-in, the client adopts
// the file and drops the updates, which belong to the replaced session. A failed
// write is logged, not returned: the data was already fetched.
func (c *Client) saveCookieUpdates(updates []*http.Cookie, host, path string, session int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// No other process may save a sign-in between the comparison and the write.
	if len(updates) > 0 {
		defer lockDir(filepath.Dir(resolvePath(c.cookieFile)))()
	}
	current, err := LoadCookies(c.cookieFile)
	if err == nil && !slices.Equal(current, c.onFile) {
		c.cookies, c.onFile = current, current
		c.session++
	}
	if session != c.session {
		return
	}
	merged, changed := mergeCookies(c.cookies, updates, host, path, c.now())
	c.cookies = merged
	// A missing or unreadable file is left alone: the user may have deleted it
	// to sign out.
	if !changed || err != nil {
		return
	}
	if err := writeCookies(c.cookieFile, merged); err != nil {
		c.logger.Warn("Could not save updated eBay cookies", "error", err)
		return
	}
	c.onFile = merged
}
