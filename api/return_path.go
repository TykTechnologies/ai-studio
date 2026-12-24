package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
)

// returnParam names the page to open after signing in, on the login page and
// on the SSO start link. The login page's side of it is
// ui/admin-frontend/src/admin/utils/authRedirect.js.
const returnParam = "next"

// maxReturnPath is the longest return path accepted, as in authRedirect.js.
const maxReturnPath = 2048

// publicPages are the sign-in and password pages: nothing to come back to.
var publicPages = []string{"/login", "/register", "/forgot-password", "/reset-password", "/auth/forgot-password", "/auth/reset-password"}

// safeReturnPath reports whether raw, a path without the base path, may be
// opened after signing in: only a page of this Studio, never another host.
// The rules are those of safeReturnPath in authRedirect.js; change both
// together. Browsers read "//host" and "/\host" as another host; "//" is
// refused anywhere in the path, as servers and proxies differ in merging it.
func safeReturnPath(raw string) bool {
	if len(raw) > maxReturnPath || !strings.HasPrefix(raw, "/") {
		return false
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return false
	}
	page := raw
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		page = raw[:i]
	}
	if strings.Contains(page, "//") {
		return false
	}
	page, ok := resolveDotSegments(page)
	if !ok || page == "/" {
		return false
	}
	return !slices.ContainsFunc(publicPages, func(p string) bool { return page == p || strings.HasPrefix(page, p+"/") })
}

// resolveDotSegments resolves "." and ".." as a browser does, also written
// with %2e. A path that climbs above its root is not ok: under a base path
// that is outside Studio.
func resolveDotSegments(path string) (resolved string, ok bool) {
	var out []string
	segments := strings.Split(path, "/")[1:]
	for i, s := range segments {
		last := i == len(segments)-1
		switch strings.ReplaceAll(strings.ToLower(s), "%2e", ".") {
		case ".":
		case "..":
			if len(out) == 0 {
				return "", false
			}
			out = out[:len(out)-1]
		default:
			out = append(out, s)
			continue
		}
		if last {
			out = append(out, "")
		}
	}
	return "/" + strings.Join(out, "/"), true
}

// sendToLogin sends a signed-out browser that opened a page of the server to
// the sign-in page, with the page to come back to (AuthMiddlewareOr). Other
// callers get the 401. Nothing is read from the request but its own address,
// so this never redirects to an OAuth client.
func (a *API) sendToLogin(c *gin.Context) bool {
	if c.Request.Method != http.MethodGet || c.GetHeader("Authorization") != "" ||
		!strings.Contains(strings.ToLower(c.GetHeader("Accept")), "text/html") {
		return false
	}
	back := c.Request.URL.EscapedPath()
	if q := c.Request.URL.RawQuery; q != "" {
		// Browsers leave a backslash in a query as it is.
		back += "?" + strings.ReplaceAll(q, `\`, "%5C")
	}

	target := a.publicPath("/login")
	if a.config.LocalAccountsEnabled() {
		if safeReturnPath(back) {
			target += "?" + url.Values{returnParam: {back}}.Encode()
		}
	} else if target = a.config.HostLoginURL; target == "" {
		return false
	} else {
		// As hostSignInURL in authRedirect.js: the path as the browser sees it.
		target = strings.ReplaceAll(target, "{return_to}", strings.ReplaceAll(url.QueryEscape(a.publicPath(back)), "+", "%20"))
	}
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusFound, target)
	return true
}
