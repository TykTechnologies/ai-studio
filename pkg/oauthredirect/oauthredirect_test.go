package oauthredirect

import (
	"errors"
	"strings"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		uri      string
		wantKind Kind
		wantHost string
	}{
		{"https://client.example.com/callback", KindHTTPS, "client.example.com"},
		{"https://client.example.com:8443/cb?x=1", KindHTTPS, "client.example.com:8443"},
		{"http://localhost:7070/callback", KindLoopback, "localhost:7070"},
		{"http://LOCALHOST/cb", KindLoopback, "LOCALHOST"},
		{"http://127.0.0.1:33418/callback", KindLoopback, "127.0.0.1:33418"},
		{"http://127.8.9.10/cb", KindLoopback, "127.8.9.10"},
		{"http://[::1]:9000/cb", KindLoopback, "[::1]:9000"},
		{"https://localhost:3000/cb", KindLoopback, "localhost:3000"},
		{"cursor://anysphere.cursor-retrieval/oauth/callback", KindCustomScheme, "cursor://anysphere.cursor-retrieval"},
		{"vscode://vscode.github-authentication/did-authenticate", KindCustomScheme, "vscode://vscode.github-authentication"},
		{"com.example.app:/oauth2redirect", KindCustomScheme, "com.example.app:"},
	}
	for _, tc := range cases {
		t.Run(tc.uri, func(t *testing.T) {
			kind, host, err := Policy{}.Classify(tc.uri)
			if err != nil {
				t.Fatalf("Classify(%q) refused: %v", tc.uri, err)
			}
			if kind != tc.wantKind || host != tc.wantHost {
				t.Fatalf("Classify(%q) = %s %q, want %s %q", tc.uri, kind, host, tc.wantKind, tc.wantHost)
			}
		})
	}
}

func TestClassify_Refused(t *testing.T) {
	for _, uri := range []string{
		"",
		" https://client.example.com/cb",
		"/relative/callback",
		"client.example.com/cb",
		"http://client.example.com/callback",
		"http://10.0.0.5/cb",
		"http://localhost.evil.com/cb",
		"http://127.0.0.1.nip.io/cb",
		"https:///no-host",
		"https://client.example.com/cb#frag",
		"https://a.example.com/cb,https://b.example.com/cb",
		"javascript:alert(document.cookie)",
		"JavaScript://%0aalert(1)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
		"vbscript:msgbox(1)",
		"blob:https://example.com/uuid",
		"about:blank",
		"https://good.example.com@evil.example.com/cb",
		"https://user:pass@client.example.com/cb",
		"http://localhost@evil.example.com/cb",
		"cursor://user@anysphere.cursor-retrieval/cb",
		"web+evil:/cb",
		"WEB+evil://x/cb",
		"ws://localhost:1/cb",
		"wss://client.example.com/cb",
		"ftp://client.example.com/cb",
		"view-source:https://client.example.com/",
		"jar:https://client.example.com/a.jar!/",
		"intent://cb#Intent;scheme=x;end",
		"intent://cb",
		"mailto:someone@example.com",
		// Single-label schemes that are not a known MCP client's.
		"chrome-extension://abcdefghijklmnop/cb",
		"evil:alert(1)",
		"cursorx://anysphere.cursor-mcp/oauth/callback",
		"vscodex://cb",
		// Not reverse-domain: an empty label.
		"cursor.://cb",
		".example.app:/cb",
		"com..example:/cb",
	} {
		t.Run(uri, func(t *testing.T) {
			if _, _, err := (Policy{}).Classify(uri); !errors.Is(err, ErrInvalidRedirectURI) {
				t.Fatalf("Classify(%q) = %v, want ErrInvalidRedirectURI", uri, err)
			}
		})
	}
}

func TestParsePolicy(t *testing.T) {
	for _, policy := range []string{"", "open", " OPEN "} {
		p, err := ParsePolicy(policy, "", "")
		if err != nil || p.IsAllowlist() {
			t.Fatalf("ParsePolicy(%q) = %+v, %v; want open", policy, p, err)
		}
	}
	if _, err := ParsePolicy("closed", "", ""); err == nil {
		t.Fatal("an unknown policy must be an error, not a fallback to open")
	}
	if _, err := ParsePolicy("allowlist", " , ", ""); err == nil {
		t.Fatal("allowlist without hosts must be an error")
	}
	if p, err := ParsePolicy("allowlist", "app.example.com", ""); err != nil || !p.IsAllowlist() {
		t.Fatalf("ParsePolicy(allowlist) = %+v, %v", p, err)
	}
	// A single-label scheme Classify would refuse must not be accepted by
	// the allowlist and then refuse every client silently: it fails at
	// start, naming the variable to add it to.
	_, err := ParsePolicy("allowlist", "localhost,zed:", "")
	if err == nil || !strings.Contains(err.Error(), EnvExtraSchemes) || !strings.Contains(err.Error(), "zed:") {
		t.Fatalf("allowlist with unlisted zed: = %v; want an error naming %s", err, EnvExtraSchemes)
	}
	for _, c := range []struct{ hosts, extra string }{
		{"zed:", "zed"},
		{"Zed:", "ZED:"},
		{"cursor:,vscode-insiders:", ""},
		{"com.example.app:", ""},
	} {
		p, err := ParsePolicy("allowlist", c.hosts, c.extra)
		if err != nil {
			t.Fatalf("ParsePolicy(allowlist, %q, %q) = %v", c.hosts, c.extra, err)
		}
		if c.hosts == "zed:" {
			if err := p.Check([]string{"zed://callback"}); err != nil {
				t.Fatalf("zed: listed in both variables must be accepted: %v", err)
			}
		}
	}
}

func TestPolicyCheck(t *testing.T) {
	open := Policy{}
	if err := open.Check([]string{"https://any.example.com/cb", "http://localhost:1/cb", "cursor://x/cb"}); err != nil {
		t.Fatalf("open policy refused valid URIs: %v", err)
	}
	if err := open.Check(nil); !errors.Is(err, ErrInvalidRedirectURI) {
		t.Fatalf("no URIs: %v", err)
	}
	if err := open.Check([]string{"https://ok.example.com/cb", "javascript:alert(1)"}); !errors.Is(err, ErrInvalidRedirectURI) {
		t.Fatalf("one bad URI must refuse the lot: %v", err)
	}

	allow, err := ParsePolicy("allowlist", "App.Example.com, localhost, cursor:", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{
		"https://app.example.com/cb",
		"https://app.example.com:8443/cb",
		"http://localhost:7070/cb",
		"cursor://anysphere.cursor-retrieval/oauth/callback",
	} {
		if err := allow.Check([]string{ok}); err != nil {
			t.Errorf("allowlist refused %q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"https://other.example.com/cb",
		"http://127.0.0.1:7070/cb",
		"vscode://vscode.github-authentication/cb",
		"javascript:alert(1)",
	} {
		if err := allow.Check([]string{bad}); !errors.Is(err, ErrInvalidRedirectURI) {
			t.Errorf("allowlist accepted %q: %v", bad, err)
		}
	}
}

// TAS-89 QA D4: private-use schemes are reverse-domain (RFC 8252 section
// 7.1) or a known MCP client's single-label scheme; the survey of Claude
// Code, Cursor and VS Code redirect URIs is on midsommar-clean-vhgj.178.
func TestRealClientRedirectURIs(t *testing.T) {
	open := Policy{}
	for client, uris := range map[string][]string{
		// Cursor sends both in one registration.
		"Cursor":                  {"cursor://anysphere.cursor-mcp/oauth/callback", "http://localhost:8787/callback"},
		"Claude Code":             {"http://localhost:3118/callback", "http://localhost/callback"},
		"VS Code":                 {"http://127.0.0.1:33418", "https://vscode.dev/redirect", "https://insiders.vscode.dev/redirect"},
		"VS Code Insiders scheme": {"vscode-insiders://vscode.github-authentication/did-authenticate"},
	} {
		if err := open.Check(uris); err != nil {
			t.Errorf("%s's redirect URIs refused: %v", client, err)
		}
	}
	// URI schemes are case-insensitive (RFC 3986 section 3.1), so Cursor:
	// is cursor:, not a near miss that slips past the list.
	kind, host, err := open.Classify("Cursor://anysphere.cursor-mcp/oauth/callback")
	if err != nil || kind != KindCustomScheme || host != "cursor://anysphere.cursor-mcp" {
		t.Errorf("Cursor: = %s %q, %v", kind, host, err)
	}
	// One URI outside the rules refuses the whole registration.
	if err := open.Check([]string{"http://localhost:8787/callback", "cursorx://anysphere.cursor-mcp/oauth/callback"}); !errors.Is(err, ErrInvalidRedirectURI) {
		t.Errorf("cursorx: accepted alongside a loopback URI: %v", err)
	}
}

func TestExtraRedirectSchemes(t *testing.T) {
	p, err := ParsePolicy("", "", " Zed , warp: ")
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{"zed://oauth/cb", "warp://cb", "cursor://anysphere.cursor-mcp/oauth/callback"} {
		if _, _, err := p.Classify(ok); err != nil {
			t.Errorf("%q refused with OAUTH_EXTRA_REDIRECT_SCHEMES set: %v", ok, err)
		}
	}
	if _, _, err := p.Classify("evil:alert(1)"); !errors.Is(err, ErrInvalidRedirectURI) {
		t.Errorf("evil: accepted: %v", err)
	}
	if _, _, err := (Policy{}).Classify("zed://oauth/cb"); !errors.Is(err, ErrInvalidRedirectURI) {
		t.Errorf("zed: accepted without OAUTH_EXTRA_REDIRECT_SCHEMES: %v", err)
	}

	// A scheme that is always refused cannot be listed: the setting is an
	// error, so Studio refuses to start rather than accept it.
	for _, bad := range []string{"javascript", "data:", "file", "VBScript", "about", "blob", "web+evil", "https", "chrome extension", "1abc"} {
		if _, err := ParsePolicy("", "", "zed,"+bad); err == nil {
			t.Errorf("OAUTH_EXTRA_REDIRECT_SCHEMES=%q accepted", "zed,"+bad)
		}
	}

	// The allowlist policy still narrows extra schemes to its own list.
	allow, err := ParsePolicy("allowlist", "localhost", "zed")
	if err != nil {
		t.Fatal(err)
	}
	if err := allow.Check([]string{"zed://cb"}); !errors.Is(err, ErrInvalidRedirectURI) {
		t.Errorf("allowlist accepted zed: not in OAUTH_REGISTRATION_REDIRECT_HOSTS: %v", err)
	}
}

func TestLoopbackMatch(t *testing.T) {
	for _, tc := range []struct {
		registered, requested string
		want                  bool
	}{
		{"http://127.0.0.1/callback", "http://127.0.0.1:53123/callback", true},
		{"http://127.0.0.1:8080/callback", "http://127.0.0.1:9090/callback", true},
		{"http://[::1]/cb", "http://[::1]:4000/cb", true},
		{"http://localhost/cb", "http://localhost:4000/cb", true},
		{"http://LOCALHOST/cb", "http://localhost:4000/cb", true},
		{"http://127.0.0.1/cb?a=1", "http://127.0.0.1:1/cb?a=1", true},
		{"http://127.0.0.1/cb", "http://127.0.0.1:1/other", false},
		{"http://127.0.0.1/cb", "http://127.0.0.1:1/cb?a=1", false},
		{"http://127.0.0.1/cb", "http://localhost:1/cb", false},
		{"http://127.0.0.1/cb", "http://[::1]:1/cb", false},
		{"http://127.0.0.1/cb", "https://127.0.0.1:1/cb", false},
		{"http://127.0.0.1/cb", "http://user@127.0.0.1:1/cb", false},
		{"http://127.0.0.1/cb", "http://127.0.0.1:1/cb#f", false},
		{"http://example.com/cb", "http://example.com:1/cb", false},
		{"https://example.com/cb", "https://example.com:8443/cb", false},
		{"cursor://app/cb", "cursor://app:1/cb", false},
	} {
		if got := LoopbackMatch(tc.registered, tc.requested); got != tc.want {
			t.Errorf("LoopbackMatch(%q, %q) = %v, want %v", tc.registered, tc.requested, got, tc.want)
		}
	}
}
