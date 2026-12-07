package ebay

import (
	"errors"
	"fmt"
)

// Sentinel errors. Match them with errors.Is. No error produced by this
// package contains cookie values or response bodies.
var (
	// ErrAuthRequired means the saved session is signed out or expired. The
	// user has to sign in again and save fresh cookies.
	ErrAuthRequired = errors.New("ebay: sign-in required; sign in to eBay again and save fresh cookies")

	// ErrCaptcha means eBay answered with a bot check instead of data. The
	// session may still be valid; solving the check in a browser clears it.
	ErrCaptcha = errors.New("ebay: bot check (captcha) required; open eBay in a browser and complete it")

	// ErrDailyLimit means the account hit eBay's daily page cap.
	ErrDailyLimit = errors.New("ebay: daily page limit exceeded; try again tomorrow")

	// ErrRateLimited means eBay returned HTTP 429.
	ErrRateLimited = errors.New("ebay: rate limited; wait before trying again")

	// ErrOrderNotFound means eBay has no such order for the signed-in account.
	ErrOrderNotFound = errors.New("ebay: order not found")

	// ErrUnsupportedOrder means the order page was readable but its amounts do
	// not add up or mix currencies, for example because of a payment row that
	// this package does not know. If it affects every order, the page changed.
	ErrUnsupportedOrder = errors.New("ebay: unsupported order")

	// ErrUnexpectedResponse means eBay answered successfully but the content
	// did not have the expected shape, usually because the page changed.
	ErrUnexpectedResponse = errors.New("ebay: unexpected response")

	// ErrEmptyCookieFile means the cookie file parsed but holds no cookies.
	ErrEmptyCookieFile = errors.New("ebay: cookie file is empty")

	// ErrInvalidCookieFile means the cookie file is not a JSON cookie array.
	ErrInvalidCookieFile = errors.New("ebay: cookie file is not a valid JSON array of cookies")
)

// APIError is an HTTP status that none of the sentinel errors describe.
type APIError struct {
	StatusCode int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("ebay: unexpected HTTP status %d", e.StatusCode)
}
