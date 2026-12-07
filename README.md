# ebay-go

Go client for reading your own eBay purchase history. It uses the same
endpoints as eBay's Purchases page and only the Go standard library.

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

eBay lists a total of 0 for a fully refunded or canceled order, so
`OrderSummary.Total` is not always the amount originally charged. `GetOrder`
loads an order's detail page, and `OrderDetail.Charged()` returns that amount:

```go
order, err := client.GetOrder(ctx, orders[0].ID)
```

`GetOrder` returns an error when a required amount is missing or the amounts do
not add up. Each call loads one page, and eBay caps those per account per day.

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

`expires` is in Unix seconds; 0 or a negative number marks a session cookie.
Include session cookies, because eBay's sign-in depends on them.

Use `SaveCookies` to write the file. It replaces the file atomically with mode
0600 and creates a missing directory with mode 0700. The client also saves the
cookie updates that eBay sends. Treat the file like a password: anyone who has
it can use your eBay session.

## Errors

Match these with `errors.Is`:

| Error | Meaning |
| --- | --- |
| `ErrAuthRequired` | Signed out or expired; save fresh cookies |
| `ErrCaptcha` | eBay wants a bot check completed in a browser |
| `ErrDailyLimit` | The account's daily page cap was reached |
| `ErrRateLimited` | HTTP 429 |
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
  page before you rely on them.

## Caveats

This is an unofficial client and is not affiliated with eBay. The endpoints can
change at any time. eBay's robots.txt prohibits automated access without
permission. The client is meant for personal, low-volume use with your own
account; you are responsible for complying with eBay's terms.

## License

MIT
