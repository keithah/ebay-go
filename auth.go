package ebay

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const cookieRootDomain = "ebay.com"

// Cookie is one saved browser cookie.
type Cookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
	Path   string `json:"path"`
	// Expires is in Unix seconds. Zero or negative marks a session cookie,
	// which is kept in the file and always sent.
	Expires  float64 `json:"expires"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
}

// DefaultCookiePath returns $HOME/.ebay-api/cookies.json.
func DefaultCookiePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".ebay-api", "cookies.json"), nil
}

// LoadCookies reads a JSON array of cookies from path.
func LoadCookies(path string) ([]Cookie, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read cookie file: %w", err)
	}
	var cookies []Cookie
	// The decoder's error can quote file content, so it is not wrapped.
	if json.Unmarshal(data, &cookies) != nil {
		return nil, ErrInvalidCookieFile
	}
	if len(cookies) == 0 {
		return nil, ErrEmptyCookieFile
	}
	return cookies, nil
}

// SaveCookies atomically replaces the cookie file at path. The file gets mode
// 0600, and missing parent directories are created with mode 0700. If path is a
// symbolic link, the file it points to is replaced.
func SaveCookies(path string, cookies []Cookie) error {
	if len(cookies) == 0 {
		return ErrEmptyCookieFile
	}
	dir := filepath.Dir(resolvePath(path))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create cookie dir: %w", err)
	}
	defer lockDir(dir)()
	return writeCookies(path, cookies)
}

// resolvePath follows symbolic links. A path that does not exist stays as is.
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// writeCookies is SaveCookies for callers that hold the lock on the directory,
// which must exist.
func writeCookies(path string, cookies []Cookie) error {
	if len(cookies) == 0 {
		return ErrEmptyCookieFile
	}
	data, err := json.MarshalIndent(cookies, "", "  ")
	if err != nil {
		return fmt.Errorf("encode cookies: %w", err)
	}
	path = resolvePath(path)
	// os.CreateTemp creates the file with mode 0600.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cookies-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary cookie file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()

	_, err = tmp.Write(append(data, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write temporary cookie file: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace cookie file: %w", err)
	}
	return nil
}

// cookieHeader builds the Cookie header for a request. It is assembled by hand
// because http.Request.AddCookie rewrites values it considers unusual, and
// eBay needs its cookies replayed byte for byte.
func cookieHeader(cookies []Cookie, host, path string, now time.Time) string {
	var matched []Cookie
	for _, ck := range cookies {
		if ck.Name == "" || !headerSafe(ck.Name) || !headerSafe(ck.Value) {
			continue
		}
		if ck.expired(now) || !domainMatches(host, ck.domain()) || !pathMatches(path, ck.path()) {
			continue
		}
		matched = append(matched, ck)
	}
	slices.SortStableFunc(matched, func(a, b Cookie) int {
		return cmp.Compare(len(b.path()), len(a.path()))
	})
	pairs := make([]string, len(matched))
	for i, ck := range matched {
		pairs[i] = ck.Name + "=" + ck.Value
	}
	return strings.Join(pairs, "; ")
}

// mergeCookies applies the Set-Cookie updates from a response to host/path and
// reports whether anything changed. The input slice is not modified.
func mergeCookies(cookies []Cookie, updates []*http.Cookie, host, reqPath string, now time.Time) ([]Cookie, bool) {
	out := slices.Clone(cookies)
	changed := false
	for _, u := range updates {
		ck, ok := fromSetCookie(u, host, reqPath, now)
		if !ok {
			continue
		}
		i := slices.IndexFunc(out, func(old Cookie) bool {
			return old.Name == ck.Name && old.domain() == ck.domain() && old.path() == ck.path()
		})
		switch {
		case ck.expired(now):
			if i >= 0 {
				out = slices.Delete(out, i, i+1)
				changed = true
			}
		case i < 0:
			out = append(out, ck)
			changed = true
		case out[i] != ck:
			out[i] = ck
			changed = true
		}
	}
	return out, changed
}

func fromSetCookie(u *http.Cookie, host, reqPath string, now time.Time) (Cookie, bool) {
	ck := Cookie{
		Name: u.Name, Value: u.Value, Domain: host, Path: u.Path,
		Secure: u.Secure, HTTPOnly: u.HttpOnly,
	}
	if u.Quoted {
		ck.Value = `"` + u.Value + `"`
	}
	if u.Domain != "" {
		ck.Domain = "." + strings.ToLower(strings.TrimPrefix(u.Domain, "."))
		if !domainMatches(host, ck.domain()) || !domainMatches(ck.domain(), cookieRootDomain) {
			return Cookie{}, false
		}
	}
	if !strings.HasPrefix(ck.Path, "/") {
		ck.Path = "/"
		if i := strings.LastIndex(reqPath, "/"); i > 0 {
			ck.Path = reqPath[:i]
		}
	}
	// Max-Age takes precedence over Expires.
	switch {
	case u.MaxAge < 0:
		ck.Expires = 1
	case u.MaxAge > 0:
		ck.Expires = float64(now.Unix() + int64(u.MaxAge))
	case !u.Expires.IsZero():
		// Expires at or before the epoch means "delete", not "session".
		ck.Expires = float64(max(u.Expires.Unix(), 1))
	}
	return ck, true
}

func (c Cookie) expired(now time.Time) bool {
	return c.Expires > 0 && c.Expires <= float64(now.Unix())
}

func (c Cookie) domain() string {
	if d := strings.ToLower(strings.TrimPrefix(c.Domain, ".")); d != "" {
		return d
	}
	return cookieRootDomain
}

func (c Cookie) path() string {
	if c.Path == "" {
		return "/"
	}
	return c.Path
}

func domainMatches(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func pathMatches(reqPath, cookiePath string) bool {
	rest, ok := strings.CutPrefix(reqPath, cookiePath)
	return ok && (rest == "" || strings.HasSuffix(cookiePath, "/") || rest[0] == '/')
}

func headerSafe(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f || r == ';' })
}
