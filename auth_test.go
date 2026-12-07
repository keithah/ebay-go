package ebay

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var testNow = time.Date(2031, 3, 10, 20, 0, 0, 0, time.UTC)

func TestCookieFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new-dir", "cookies.json")
	want := []Cookie{
		{Name: "persistent", Value: "fake^value%3D1", Domain: ".ebay.com", Path: "/", Expires: 1999999999.5, Secure: true, HTTPOnly: true},
		{Name: "session", Value: `"fake, quoted"`, Domain: "www.ebay.com", Path: "/mye"},
	}
	if err := SaveCookies(path, want[:1]); err != nil {
		t.Fatal(err)
	}
	// A loosened mode is tightened again on the next save.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveCookies(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCookies(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for p, mode := range map[string]fs.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s mode = %o, want %o", p, info.Mode().Perm(), mode)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Errorf("temporary files left behind: %v, %v", entries, err)
	}
}

func TestLoadCookiesErrors(t *testing.T) {
	tests := []struct {
		name, content string
		want          error
	}{
		{"empty array", `[]`, ErrEmptyCookieFile},
		{"not JSON", `s=topsecret`, ErrInvalidCookieFile},
		{"wrong type", `[{"name":"s","value":7654321}]`, ErrInvalidCookieFile},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cookies.json")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadCookies(path)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if strings.Contains(err.Error(), "topsecret") || strings.Contains(err.Error(), "7654321") {
				t.Errorf("error leaks file content: %v", err)
			}
		})
	}
	if _, err := LoadCookies(filepath.Join(t.TempDir(), "missing.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: err = %v, want fs.ErrNotExist", err)
	}
}

func TestDefaultCookiePath(t *testing.T) {
	t.Setenv("HOME", "/fake-home")
	got, err := DefaultCookiePath()
	if err != nil || got != filepath.Join("/fake-home", ".ebay-api", "cookies.json") {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestCookieHeader(t *testing.T) {
	past, future := float64(testNow.Unix()-1), float64(testNow.Unix()+60)
	cookies := []Cookie{
		{Name: "all", Value: "a^b, c", Domain: ".ebay.com", Path: "/", Expires: future},
		{Name: "session", Value: "x=y", Domain: ".ebay.com", Path: "/", Expires: -1},
		{Name: "bare", Value: "1"},
		{Name: "scoped", Value: "2", Domain: "www.ebay.com", Path: "/mye"},
		{Name: "expired", Value: "3", Domain: ".ebay.com", Path: "/", Expires: past},
		{Name: "otherhost", Value: "4", Domain: "order.ebay.com", Path: "/"},
		{Name: "lookalike", Value: "5", Domain: "bay.com", Path: "/"},
		{Name: "otherpath", Value: "6", Domain: ".ebay.com", Path: "/my"},
		{Name: "unsafe", Value: "7\r\nX: y", Domain: ".ebay.com", Path: "/"},
	}
	got := cookieHeader(cookies, wwwHost, "/mye/x", testNow)
	if want := "scoped=2; all=a^b, c; session=x=y; bare=1"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestMergeCookies(t *testing.T) {
	base := []Cookie{
		{Name: "keep", Value: "1", Domain: ".ebay.com", Path: "/"},
		{Name: "s", Value: "old", Domain: ".ebay.com", Path: "/"},
	}
	future := testNow.Add(time.Hour)
	tests := []struct {
		name   string
		header string
		want   []Cookie
	}{
		{"replace", "s=new; Domain=ebay.com; Path=/; Secure; HttpOnly", []Cookie{
			base[0], {Name: "s", Value: "new", Domain: ".ebay.com", Path: "/", Secure: true, HTTPOnly: true}}},
		{"same value", "s=old; Domain=.ebay.com; Path=/", nil},
		{"add host-only with default path", `n="q"; Max-Age=60`, []Cookie{
			base[0], base[1], {Name: "n", Value: `"q"`, Domain: wwwHost, Path: "/mye", Expires: float64(testNow.Unix() + 60)}}},
		{"expires", "n=v; Domain=.ebay.com; Path=/; Expires=" + future.Format(http.TimeFormat), []Cookie{
			base[0], base[1], {Name: "n", Value: "v", Domain: ".ebay.com", Path: "/", Expires: float64(future.Unix())}}},
		{"delete by max-age", "s=; Domain=.ebay.com; Path=/; Max-Age=0", base[:1]},
		{"delete by epoch", "s=; Domain=.ebay.com; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT", base[:1]},
		{"foreign domain", "s=evil; Domain=.example.com; Path=/", nil},
		{"top-level domain", "s=evil; Domain=.com; Path=/", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := http.Response{Header: http.Header{"Set-Cookie": {tt.header}}}
			got, changed := mergeCookies(base, resp.Cookies(), wwwHost, "/mye/get", testNow)
			want := tt.want
			if want == nil {
				want = base
			}
			if changed != (tt.want != nil) || !reflect.DeepEqual(got, want) {
				t.Errorf("changed=%v got %+v\nwant %+v", changed, got, want)
			}
		})
	}
}

func TestSaveCookiesFollowsSymlink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target.json"), filepath.Join(dir, "link.json")
	first := []Cookie{{Name: "s", Value: "first-fake"}}
	if err := SaveCookies(target, first); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks are not available")
	}
	second := []Cookie{{Name: "s", Value: "second-fake"}}
	if err := SaveCookies(link, second); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadCookies(target); err != nil || got[0] != second[0] {
		t.Errorf("target was not updated: %v", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link was replaced: %v", err)
	}
}

// Whichever of the two finishes last, the new sign-in must be what is left.
func TestSignInSavedDuringCookieUpdateSurvives(t *testing.T) {
	if !canLock {
		t.Skip("cookie files are not locked on this platform")
	}
	signIn := []Cookie{{Name: "s", Value: "new-fake", Domain: ".ebay.com", Path: "/"}}
	for i := range 200 {
		c := newTestClient(t, func(http.ResponseWriter, *http.Request) {})
		var wg sync.WaitGroup
		wg.Go(func() {
			c.saveCookieUpdates([]*http.Cookie{{Name: "s", Value: "old-rotated", Domain: ".ebay.com", Path: "/"}}, wwwHost, listPath, 0)
		})
		wg.Go(func() {
			if err := SaveCookies(c.cookieFile, signIn); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if saved, err := LoadCookies(c.cookieFile); err != nil || len(saved) != 1 || saved[0] != signIn[0] {
			t.Fatalf("round %d: the new sign-in was lost (%v)", i, err)
		}
	}
}

func TestLockDirGivesUp(t *testing.T) {
	if !canLock {
		t.Skip("cookie files are not locked on this platform")
	}
	dir := t.TempDir()
	defer lockDir(dir)()
	start := time.Now()
	lockDir(dir)()
	if d := time.Since(start); d < lockTimeout || d > lockTimeout+5*time.Second {
		t.Errorf("waited %v for a held lock, want about %v", d, lockTimeout)
	}
}
