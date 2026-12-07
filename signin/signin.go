// Package signin creates the cookie file that package ebay needs. It opens an
// installed browser with its own profile, waits for the user to sign in to eBay
// by hand, and saves the eBay cookies. It never handles the user's password.
package signin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/keithah/ebay-go"
)

const (
	purchasesURL  = "https://www.ebay.com/mye/myebay/purchase"
	signInTimeout = 10 * time.Minute
	pollInterval  = 2 * time.Second
	// checkPause is the pause between requests to eBay that test the cookies.
	checkPause = 10 * time.Second
)

// Errors returned by Run. Match them with errors.Is. Run also returns the
// errors of package ebay, such as ebay.ErrCaptcha, when eBay refuses the new
// cookies.
var (
	// ErrUnsupportedPlatform means that Run does not work on this operating
	// system. The cookie file has to be created by hand.
	ErrUnsupportedPlatform = errors.New("browser sign-in is not supported on Windows")

	// ErrNoBrowser means that no supported browser is installed in a usual
	// place. Options.BrowserPath can name one.
	ErrNoBrowser = errors.New("found no Google Chrome, Microsoft Edge, or Chromium")

	// ErrTimeout means that the user did not finish signing in within 10 minutes.
	ErrTimeout = errors.New("timed out after 10 minutes without a completed sign-in")

	// ErrWindowClosed means that the user closed the browser window.
	ErrWindowClosed = errors.New("the browser window was closed before sign-in finished")
)

// Options configures Run. Every field is optional.
type Options struct {
	// BrowserPath is the browser program. Empty means an installed Chrome,
	// Edge, or Chromium.
	BrowserPath string
	// ProfileDir is the browser's own profile, which gives access to the eBay
	// account. It is created if missing and kept, so a later run can reuse the
	// sign-in. Empty means $HOME/.ebay-api/browser-profile. A browser from a
	// Linux Snap cannot open hidden directories, so it always uses
	// $HOME/snap/<name>/common/ebay-go-profile instead.
	ProfileDir string
	// CookieFile is replaced only after eBay has accepted the new cookies.
	// Empty means ebay.DefaultCookiePath().
	CookieFile string
	// Out receives instructions for the user. Nil discards them.
	Out io.Writer
}

// Run opens the browser and returns when the sign-in is saved, or with an
// error when it failed. The browser is closed in both cases. If ctx ends first,
// the error wraps ctx.Err().
func Run(ctx context.Context, opts Options) error {
	if err := checkPlatform(runtime.GOOS); err != nil {
		return err
	}
	path, err := findBrowser(opts.BrowserPath, runtime.GOOS, exec.LookPath)
	if err != nil {
		return err
	}
	opts.BrowserPath = path
	if opts.CookieFile == "" {
		if opts.CookieFile, err = ebay.DefaultCookiePath(); err != nil {
			return err
		}
	}
	if opts.ProfileDir == "" || runtime.GOOS == "linux" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve home directory: %w", err)
		}
		opts.ProfileDir = browserProfileDir(path, home, opts.ProfileDir)
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	return (&flow{Options: opts, launch: launchBrowser}).run(ctx)
}

// flow is Run with the browser and the network replaceable by tests.
type flow struct {
	Options
	launch     func(path string, args []string) (*process, error)
	httpClient *http.Client // nil means the default of package ebay
}

func (f *flow) run(ctx context.Context) error {
	if info, err := os.Stat(f.CookieFile); err == nil && info.IsDir() {
		return fmt.Errorf("cookie file %q is a directory", f.CookieFile)
	}
	if err := os.MkdirAll(f.ProfileDir, 0o700); err != nil {
		return fmt.Errorf("create browser profile: %w", err)
	}
	if err := os.Chmod(f.ProfileDir, 0o700); err != nil {
		return fmt.Errorf("secure browser profile: %w", err)
	}
	if _, err := fmt.Fprint(f.Out, `Opening a browser window for eBay.
Sign in there, and tick "Stay signed in" if eBay offers it. If eBay shows a
CAPTCHA, complete it in the window. You sign in on eBay's own page; this
program never sees your password.
Waiting up to 10 minutes.
`); err != nil {
		return fmt.Errorf("write instructions: %w", err)
	}

	callerCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	proc, err := f.launch(f.BrowserPath, browserArgs(f.ProfileDir))
	if err != nil {
		return err
	}
	b := attach(proc)
	defer b.shutdown()

	cookies, err := f.waitForSignIn(ctx, b)
	if err != nil {
		// A canceled context also fails the request that was in progress.
		switch {
		case callerCtx.Err() != nil:
			return fmt.Errorf("stopped before sign-in finished: %w", callerCtx.Err())
		case ctx.Err() != nil:
			return ErrTimeout
		}
		return err
	}
	if err := ebay.SaveCookies(f.CookieFile, cookies); err != nil {
		return fmt.Errorf("save eBay cookies: %w", err)
	}
	return nil
}

// waitForSignIn returns cookies that eBay has accepted.
func (f *flow) waitForSignIn(ctx context.Context, b *browser) ([]ebay.Cookie, error) {
	var (
		connected  bool
		hadTab     bool
		emptyPolls int
		nextCheck  time.Time
	)
	poll := time.NewTicker(pollInterval)
	defer poll.Stop()
	for {
		urls, err := b.pageURLs(ctx)
		switch {
		case errors.Is(err, errDisconnected) && !connected:
			// A browser whose profile is already open exits at once.
			return nil, fmt.Errorf("the browser exited before sign-in could start; close any window that still uses the profile %q, and sign in from a desktop session", f.ProfileDir)
		case errors.Is(err, errDisconnected):
			return nil, ErrWindowClosed
		case err != nil:
			return nil, err
		}
		connected = true

		// On macOS the browser keeps running without windows. One empty poll
		// can be a tab that is being replaced.
		if len(urls) > 0 {
			hadTab, emptyPolls = true, 0
		} else if emptyPolls++; hadTab && emptyPolls >= 2 {
			return nil, ErrWindowClosed
		}

		// The purchases URL also shows briefly before eBay redirects to the
		// sign-in page, so only a request to eBay proves the sign-in.
		if anyPurchasesPage(urls) && !time.Now().Before(nextCheck) {
			cookies, err := b.cookies(ctx)
			if errors.Is(err, errDisconnected) {
				return nil, ErrWindowClosed
			}
			if err != nil {
				return nil, err
			}
			if len(cookies) > 0 {
				accepted, err := f.verify(ctx, cookies)
				if err == nil {
					return accepted, nil
				}
				if !errors.Is(err, ebay.ErrAuthRequired) {
					return nil, err
				}
				nextCheck = time.Now().Add(checkPause)
			}
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-b.exited:
			return nil, ErrWindowClosed
		case <-poll.C:
		}
	}
}

// verify makes one request to eBay with the cookies. It returns them with the
// updates that eBay sent. The client needs a file, so they go through a private
// temporary directory, which also catches the client's own temporary files.
func (f *flow) verify(ctx context.Context, cookies []ebay.Cookie) (_ []ebay.Cookie, err error) {
	dir, err := os.MkdirTemp(filepath.Dir(f.ProfileDir), "verify-*")
	if err != nil {
		return nil, fmt.Errorf("create temporary directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil && err == nil {
			err = fmt.Errorf("remove temporary cookies: %w", removeErr)
		}
	}()
	file := filepath.Join(dir, "cookies.json")
	if err := ebay.SaveCookies(file, cookies); err != nil {
		return nil, fmt.Errorf("save temporary cookies: %w", err)
	}
	client, err := ebay.New(ebay.Options{CookieFile: file, HTTPClient: f.httpClient})
	if err != nil {
		return nil, fmt.Errorf("read temporary cookies: %w", err)
	}
	if err := client.HealthCheck(ctx); err != nil {
		return nil, fmt.Errorf("check the new sign-in: %w", err)
	}
	updated, err := ebay.LoadCookies(file)
	if err != nil {
		return nil, fmt.Errorf("read temporary cookies: %w", err)
	}
	return updated, nil
}

func anyPurchasesPage(urls []string) bool {
	for _, raw := range urls {
		if isPurchasesPage(raw) {
			return true
		}
	}
	return false
}

func isPurchasesPage(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host == "www.ebay.com" && strings.HasPrefix(u.Path, "/mye/")
}
