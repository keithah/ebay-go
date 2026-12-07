# ebay-go

Go client for reading your own eBay purchase history. It uses the same
endpoints as eBay's Purchases page and only the Go standard library.

It covers purchases, not sales. It does not use eBay's official Order API,
which needs a developer account and does not return the title of every item.

## Sign in

Package `signin` opens an installed browser, waits for the user to sign in to
eBay by hand, and saves the cookies that the client needs:

```go
import "github.com/keithah/ebay-go/signin"

// Lets Run close the browser and clean up after Ctrl-C.
ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
defer stop()
err := signin.Run(ctx, signin.Options{Out: os.Stdout})
```

- It works on macOS and Linux with Google Chrome, Microsoft Edge or Chromium.
  On Windows, [create the cookie file by hand](#cookie-file).
- The browser uses its own profile, by default `~/.ebay-api/browser-profile`.
  A browser from a Linux Snap uses `~/snap/<name>/common/ebay-go-profile`.
- The user signs in on eBay's own page. The package never handles the password.
- It checks the new cookies with a request to eBay and only then replaces the
  cookie file. It gives up after 10 minutes.

Run it again when a call returns `ErrAuthRequired`. How long a sign-in lasts is
not known.

## Usage

```go
client, err := ebay.New(ebay.Options{Logger: slog.Default()})
if err != nil {
	return err
}
if err := client.HealthCheck(ctx); errors.Is(err, ebay.ErrAuthRequired) {
	// Sign in to eBay again and save fresh cookies.
}
orders, err := client.ListRange(ctx, time.Now().AddDate(0, 0, -30), time.Now())
```

`ListOrders` fetches a single page. `ListRange` picks the year filters, walks
the pages and removes duplicates.

In older years, eBay can list a fully refunded order with its refund date
instead of its order date. Such an order is left out of the list, because it
cannot be placed in a date range.

eBay lists a total of 0 for a fully refunded or canceled order, so
`OrderSummary.Total` is not always the amount originally charged. `GetOrder`
loads an order's detail page, and `OrderDetail.Charged()` returns that amount:

```go
order, err := client.GetOrder(ctx, orders[0].ID)
```

`GetOrder` returns an error when a required amount is missing or the amounts do
not add up. If `IsOrderError(err)` is true, the failure concerns only that
order and you can continue with the next one. Several unexpected responses in a
row mean instead that eBay blocks the session or changed its pages.

Each `GetOrder` call loads one page, and eBay caps those per account per day.
Another project reported a limit of a few hundred, which is not verified here.
`GetOrder` neither pauses nor retries, so wait between calls, for example two
seconds.

## Cookie file

The client replays cookies from a signed-in browser session. The default path
is `~/.ebay-api/cookies.json`; set `Options.CookieFile` to change it. The file
is a JSON array:

```json
[
  {
    "name": "example",
    "value": "example-value",
    "domain": ".ebay.com",
    "path": "/",
    "expires": 1999999999,
    "secure": true,
    "httpOnly": true
  }
]
```

- `name` and `value` are required. Copy the value exactly.
- `domain` defaults to `.ebay.com`, and `path` to `/`.
- `expires` is in Unix seconds; 0 or a negative number marks a session cookie.
  Include session cookies, because eBay's sign-in depends on them.
- Include `HttpOnly` cookies. `document.cookie` does not show them, but the
  browser's developer tools list them under **Application > Cookies**.

Use `SaveCookies` to write the file from Go. It replaces the file atomically with mode
0600 and creates a missing directory with mode 0700. The client also saves the
cookie updates that eBay sends. Treat the file and the browser profile of
`signin` like a password: anyone who has either can use your eBay session.

## Errors

Match these with `errors.Is`:

| Error | Meaning |
| --- | --- |
| `ErrAuthRequired` | Signed out or expired; save fresh cookies |
| `ErrCaptcha` | eBay wants a bot check completed in a browser |
| `ErrDailyLimit` | The account's daily page cap was reached |
| `ErrRateLimited` | HTTP 429 |
| `ErrInvalidOrderID` | Not an eBay order number; no request was made |
| `ErrOrderNotFound` | The account has no such order |
| `ErrUnsupportedOrder` | The order's amounts do not add up, mix currencies or use an unknown foreign format |
| `ErrUnexpectedResponse` | The response shape changed |

Any other HTTP status is an `*APIError`. Errors never contain cookie values or
response bodies.

## Not verified

The client has been checked against a US account on ebay.com in English, with
orders paid in US dollars.

- **Other eBay sites**, such as ebay.co.uk and ebay.de, and other languages are
  untested. The client only uses ebay.com addresses and cookies by default.
- **Orders paid in other currencies** have not been verified with a real
  charge. Amounts such as `EUR 12.34` and `C $12.34` are parsed, but this is
  tested almost entirely with made-up data. Compare the amounts with the order
  page before you rely on them. Amounts such as `1.234,56 €` are not supported.

## Caveats

This is an unofficial client and is not affiliated with eBay. The endpoints can
change at any time. eBay's robots.txt prohibits automated access without
permission, and eBay could challenge or restrict your account. The client is
meant for personal, low-volume use with your own account; you are responsible
for complying with eBay's terms.

## License

MIT
