package signin

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// fakeBrowserEnv turns the test binary into a stand-in browser, so the tests
// cover the real process and pipe handling without opening a browser.
const fakeBrowserEnv = "EBAY_GO_TEST_FAKE_BROWSER"

func TestMain(m *testing.M) {
	mode := os.Getenv(fakeBrowserEnv)
	if mode == "" {
		os.Exit(m.Run())
	}
	if mode == "exit" {
		os.Exit(0)
	}
	// Bound the lifetime in case the test dies.
	time.AfterFunc(time.Minute, func() { os.Exit(1) })
	args, _ := json.Marshal(os.Args[1:])
	if os.WriteFile(mode, args, 0o600) != nil {
		os.Exit(1)
	}
	b := &fakeBrowser{pages: tabs("about:blank"), exit: func() { os.Exit(0) }}
	b.serve(os.NewFile(3, "in"), os.NewFile(4, "out"))
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("browser sign-in is unsupported on Windows")
	}
}

func testBinary(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	noError(t, err)
	return path
}

func TestLaunchBrowser_TalksOverPipesAndCloses(t *testing.T) {
	skipOnWindows(t)
	argsFile := filepath.Join(t.TempDir(), "args.json")
	t.Setenv(fakeBrowserEnv, argsFile)

	proc, err := launchBrowser(testBinary(t), browserArgs("/tmp/fake-profile"))
	noError(t, err)
	b := attach(proc)
	urls, err := b.pageURLs(t.Context())
	noError(t, err)
	equal(t, []string{"about:blank"}, urls)
	b.shutdown()

	data, err := os.ReadFile(argsFile)
	noError(t, err)
	var args []string
	noError(t, json.Unmarshal(data, &args))
	equal(t, []string{
		"--user-data-dir=/tmp/fake-profile",
		"--remote-debugging-pipe",
		"--no-first-run",
		"--no-default-browser-check",
		"https://www.ebay.com/mye/myebay/purchase",
	}, args)
}

// A browser whose profile is already open passes the URL on and exits.
func TestRun_ProfileInUse(t *testing.T) {
	skipOnWindows(t)
	t.Setenv(fakeBrowserEnv, "exit")
	root := t.TempDir()
	err := Run(t.Context(), Options{
		BrowserPath: testBinary(t),
		ProfileDir:  filepath.Join(root, "profile"),
		CookieFile:  filepath.Join(root, "cookies.json"),
		Out:         io.Discard,
	})
	errorContains(t, err, "exited before sign-in could start")
	errorContains(t, err, filepath.Join(root, "profile"))
	equal(t, false, exists(filepath.Join(root, "cookies.json")))
}

func TestLaunchBrowser_StartFailure(t *testing.T) {
	_, err := launchBrowser(filepath.Join(t.TempDir(), "missing"), nil)
	errorContains(t, err, "")
}

func TestFindBrowser(t *testing.T) {
	installed := func(paths ...string) func(string) (string, error) {
		return func(p string) (string, error) {
			for _, want := range paths {
				if p == want {
					return "/resolved/" + filepath.Base(p), nil
				}
			}
			return "", exec.ErrNotFound
		}
	}
	const macChrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	const macEdge = "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"

	got, err := findBrowser("", "darwin", installed(macEdge, macChrome))
	noError(t, err)
	equal(t, "/resolved/Google Chrome", got, "Chrome is preferred")

	got, err = findBrowser("", "darwin", installed(macEdge))
	noError(t, err)
	equal(t, "/resolved/Microsoft Edge", got)

	got, err = findBrowser("", "linux", installed("chromium", "microsoft-edge-stable"))
	noError(t, err)
	equal(t, "/resolved/microsoft-edge-stable", got)

	t.Setenv("ProgramFiles", "/pf")
	chrome := filepath.Join("/pf", "Google", "Chrome", "Application", "chrome.exe")
	got, err = findBrowser("", "windows", installed(chrome))
	noError(t, err)
	equal(t, "/resolved/chrome.exe", got)

	got, err = findBrowser("/opt/mine", "darwin", installed("/opt/mine", macChrome))
	noError(t, err)
	equal(t, "/resolved/mine", got, "BrowserPath overrides")

	_, err = findBrowser("/opt/missing", "darwin", installed(macChrome))
	errorContains(t, err, "/opt/missing")

	_, err = findBrowser("", "linux", func(string) (string, error) { return "", errors.New("no") })
	errorIs(t, err, ErrNoBrowser)
}

func TestCheckPlatform(t *testing.T) {
	noError(t, checkPlatform("darwin"))
	noError(t, checkPlatform("linux"))
	errorIs(t, checkPlatform("windows"), ErrUnsupportedPlatform)
}

func TestBrowserProfileDir(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		noError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	const usual = "/home/me/.example/profile"
	const snap = "/home/me/snap/chromium/common/ebay-go-profile"
	for path, want := range map[string]string{
		"/snap/bin/chromium": snap,
		write("chromium-browser", "#!/bin/sh\nexec /snap/bin/chromium \"$@\"\n"): snap,
		write("google-chrome", "#!/bin/bash\nexec /opt/google/chrome/chrome\n"):  usual,
		write("binary", "\x7fELF /snap/bin/chromium"):                            usual,
		filepath.Join(dir, "missing"):                                            usual,
	} {
		equal(t, want, browserProfileDir(path, "/home/me", usual), path)
	}
	equal(t, "/home/me/.ebay-api/browser-profile", filepath.ToSlash(browserProfileDir("/opt/chrome", "/home/me", "")))
}

// Run fills in the default paths.
func TestRun_Defaults(t *testing.T) {
	skipOnWindows(t)
	t.Setenv(fakeBrowserEnv, "exit")
	home := t.TempDir()
	t.Setenv("HOME", home)
	errorContains(t, Run(t.Context(), Options{BrowserPath: testBinary(t)}), filepath.Join(home, ".ebay-api", "browser-profile"))
	equal(t, false, exists(filepath.Join(home, ".ebay-api", "cookies.json")))
}
