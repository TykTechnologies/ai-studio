package vcsref

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

func TestCleanURL(t *testing.T) {
	const repo = "https://github.com/acme/shop"
	for raw, want := range map[string]string{
		repo:                                 repo,
		"https://github.com/acme/shop.git":   repo,
		"https://github.com/acme/shop/":      repo,
		"https://github.com/acme/shop.git/":  repo,
		"HTTPS://GitHub.com:443/acme/shop":   repo,
		"  https://github.com./acme//shop  ": repo,
		"https://github.com/acme/x/../shop":  repo,
		"git@github.com:acme/shop.git":       repo,
		"github.com:acme/shop":               repo,
		"work:acme/shop":                     "https://work/acme/shop",
		"git@github.com:/acme/shop":          repo,
		"ssh://git@github.com/acme/shop.git": repo,
		"ssh://git@github.com:22/acme/shop":  repo,
		"git+ssh://git@github.com/acme/shop": repo,

		"https://github.com/acme/shop.git .git":                       repo,
		"https://github.com/acme/shop/.git/.git":                      repo,
		"https://github.com/acme/shop/a/...git":                       repo,
		"https://github.com/acme/shop/a/b/..git.git":                  repo + "/a/b",
		"https://github.com/acme/...git":                              "",
		"https://github.com/acme/shop" + strings.Repeat("/.git", 700): repo,

		// Credentials.
		"https://s3cret@github.com/acme/shop":                              repo,
		"https://alice:s3cret@github.com/acme/shop.git":                    repo,
		"https://alice:s3@cret@github.com/acme/shop":                       "",
		"https://alice:s3%40cret@github.com/acme/shop":                     repo,
		"https://github.com/acme/shop?access_token=s3cret":                 repo,
		"https://github.com/acme/shop#s3cret":                              repo,
		"https://github.com/acme/shop#a?token=s3cret":                      repo,
		"ssh://git:s3cret@github.com/acme/shop":                            repo,
		"https://alice:s3/cret@github.com/acme/shop":                       "",
		"https://alice:123/s3cret@github.com/acme/shop":                    "",
		"https://alice:123/s3cret%40github.com/acme/shop":                  "",
		"https://alice:123/s3cret%2540github.com/acme/shop":                "",
		"alice:s3cret@github.com:acme/shop":                                repo,
		"https:alice:s3cret@github.com/acme/shop":                          "",
		"https:///s3cret@github.com/acme/shop":                             "",
		"https://github.com/acme/shop;token=s3cret":                        "",
		"https://github.com/acme/shop%3Ftoken=s3cret":                      "",
		"https://github.com\\s3cret@example.com/acme/shop":                 "",
		"https://github.com/oauth2:s3cret/acme/shop":                       "",
		"https://github.com/acme/shop&token=s3cret":                        "",
		"https://alice:s3cret@github.com:443:s3cret/acme/shop":             "",
		"https://github.com/https://alice:s3cret@github.com/acme/shop.git": "",
		"https://alice:12/s3cret#x@github.com/acme/shop":                   "",
		"https://alice:12/s3cret?x@github.com/acme/shop":                   "",
		"https://alice:p@ss/s3cret#x@github.com/acme/shop":                 "",
		"alice:s3/cret#x@github.com:acme/shop":                             "",
		"alice:s3 cret@github.com:acme/shop":                               "",
		"alice:s3@cret@github.com:acme/shop":                               "",
		"https://github.com/acme/shop?user=a@example.com":                  "",
		"https://github.com/@acme/shop":                                    "",
		"alice:s3cret":                                                     "",

		// Other addresses.
		"http://git.example.com:80/acme/shop":                          "https://git.example.com/acme/shop",
		"http://git.example.com:3000/acme/shop":                        "http://git.example.com:3000/acme/shop",
		"https://GitHub.com/Acme/Shop":                                 "https://github.com/Acme/Shop",
		"https://gitlab-ci-token:s3cret@git.example.com/acme/shop.git": "https://git.example.com/acme/shop",
		"https://acme@dev.azure.com/acme/shop/_git/a":                  "https://dev.azure.com/acme/shop/_git/a",
		"git@ssh.dev.azure.com:v3/acme/shop/a":                         "https://ssh.dev.azure.com/v3/acme/shop/a",
		"https://git.example.com:8443/acme/shop":                       "https://git.example.com:8443/acme/shop",
		"ssh://git@git.example.com:2222/acme/shop.git":                 "ssh://git.example.com:2222/acme/shop",
		"ssh://hg@hg.example.com//srv/hg/shop":                         "https://hg.example.com/srv/hg/shop",
		"svn://svn.example.com/shop/trunk":                             "svn://svn.example.com/shop/trunk",
		"svn+ssh://alice@svn.example.com/shop":                         "svn+ssh://svn.example.com/shop",
		"git://git.example.com:9418/shop.git":                          "git://git.example.com/shop",
		"https://10.0.0.4/shop":                                        "https://10.0.0.4/shop",
		"https://alice@[2001:DB8::1]:8443/shop":                        "https://[2001:db8::1]:8443/shop",
		"https://dev.azure.com/acme/My%20Shop/_git/a":                  "https://dev.azure.com/acme/My%20Shop/_git/a",
		"https://git.example.com/acme/caf%C3%A9":                       "https://git.example.com/acme/caf%C3%A9",
		"https://git.example.com/acme/café":                            "https://git.example.com/acme/caf%C3%A9",

		// Not an address on a server.
		"":                              "",
		"shop":                          "",
		"/home/alice/shop":              "",
		"../shop":                       "",
		"~/shop":                        "",
		"./a:b":                         "",
		`C:\src\shop`:                   "",
		"C:/src/shop":                   "",
		"file:///home/alice/shop":       "",
		"ext::sh -c x":                  "",
		"javascript://github.com/a":     "",
		"https://github.com":            "",
		"https://github.com/":           "",
		"https://github.com/.git":       "",
		"https://user_name/shop":        "",
		"https://[fe80::1%25eth0]/shop": "",
		"https://[::1/shop":             "",
		"https://github.com:/shop":      "",
		"https://github.com:x/shop":     "",
		"https://github.com/a%zz":       "",
		"https://github.com/a%00b":      "",
		"https://github.com/a\nb":       "",
		"https://github.com/a\xffb":     "",
		"https://github.com/" + strings.Repeat("a", MaxURL): "",
	} {
		got, ok := CleanURL(raw)
		assert.Equal(t, want, got, raw)
		assert.Equal(t, want != "", ok, raw)
		if ok {
			again, _ := CleanURL(got)
			assert.Equal(t, got, again, "cleaned twice: %s", raw)
		}
	}
}

// What git accepts as an address, with a credential in every place that can
// hold one. None survives, and cleaning twice changes nothing.
func FuzzCleanURL(f *testing.F) {
	const secret = "s3cretZQ"
	for _, seed := range []string{
		"https://github.com/acme/shop.git", "git@github.com:acme/shop", "ssh://git@host:2222/a/b", "svn+ssh://h/a",
		"https://[::1]:80/a", "C:\\x", "a:b@c/d", "https:///@", "%40", "https://a/b.git/.git",
	} {
		f.Add(seed, "https", "alice", "github.com", "acme/shop")
	}
	f.Fuzz(func(t *testing.T, raw, scheme, user, host, p string) {
		addresses := []string{
			raw,
			scheme + "://" + user + ":" + secret + "@" + host + "/" + p,
			scheme + "://" + secret + "@" + host + "/" + p,
			user + ":" + secret + "@" + host + ":" + p,
			secret + "@" + host + ":" + p,
			scheme + "://" + host + "/" + p + "?" + user + "=" + secret,
			scheme + "://" + host + "/" + p + "#" + secret,
		}
		// A password with characters that can end the host part, unescaped,
		// with the secret on both sides of them.
		for _, sep := range []string{"/", "?", "#", "\\", "@", ":", " ", "\t", "%", "//", "/#", "@/", "/x?y#", user, host, p} {
			for _, before := range []string{sep, "12" + sep, "/", "12/", "a@b/", "12?", "12#"} {
				pw := before + secret + sep + secret
				addresses = append(addresses, scheme+"://"+user+":"+pw+"@"+host+"/"+p, scheme+"://"+pw+"@"+host+"/"+p,
					user+":"+pw+"@"+host+":"+p, pw+"@"+host+":"+p, "https://"+user+":"+pw+"@github.com/acme/shop", user+":"+pw+"@github.com:acme/shop")
			}
		}
		for _, v := range addresses {
			clean, ok := CleanURL(v)
			if !ok {
				if clean != "" {
					t.Fatalf("%q refused but returned %q", v, clean)
				}
				continue
			}
			if v != raw && strings.Contains(strings.ToLower(clean), strings.ToLower(secret)) {
				t.Fatalf("%q: the credential is in %q", v, clean)
			}
			u, err := url.Parse(clean)
			if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host == "" || strings.ContainsAny(clean, "@?#") {
				t.Fatalf("%q: %q is not clean (%v)", v, clean, err)
			}
			if again, ok := CleanURL(clean); !ok || again != clean {
				t.Fatalf("%q: %q cleaned again is %q", v, clean, again)
			}
		}
	})
}

func TestCleanRevision(t *testing.T) {
	for _, v := range []string{"", "153160268", "r1234 (trunk)", "refs/heads/main@{1}", "qpvuntsm?x=1#2", "../..", "déjà-vu", strings.Repeat("a", MaxRevision)} {
		got, ok := CleanRevision(v)
		assert.True(t, ok, v)
		assert.Equal(t, v, got)
	}
	for _, v := range []string{strings.Repeat("a", MaxRevision+1), "a\x00b", "a\nb", "a\xffb"} {
		got, ok := CleanRevision(v)
		assert.False(t, ok, "%q", v)
		assert.Empty(t, got)
	}
}

func TestFromHeader(t *testing.T) {
	header := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			h.Add(kv[i], kv[i+1])
		}
		return h
	}
	const repo = "https://github.com/acme/shop"
	for name, c := range map[string]struct {
		h       http.Header
		want    Reference
		invalid []string
	}{
		"none":              {h: header()},
		"all":               {header("X-Tyk-Vcs-Type", "JJ", "X-Tyk-Vcs-Repository", repo, "X-Tyk-Vcs-Revision", "abc"), Reference{"jj", repo, "abc"}, nil},
		"no type":           {header("X-Tyk-Vcs-Repository", repo), Reference{"unknown", repo, ""}, nil},
		"another type":      {header("X-Tyk-Vcs-Type", "p4", "X-Tyk-Vcs-Repository", repo), Reference{"unknown", repo, ""}, nil},
		"revision only":     {h: header("X-Tyk-Vcs-Revision", "abc")},
		"bad revision":      {header("X-Tyk-Vcs-Type", "git", "X-Tyk-Vcs-Repository", repo, "X-Tyk-Vcs-Revision", strings.Repeat("a", 256)), Reference{"git", repo, ""}, []string{authidentity.HeaderVCSRevision}},
		"bad repository":    {header("X-Tyk-Vcs-Repository", "/home/alice/shop", "X-Tyk-Vcs-Revision", "abc"), Reference{}, []string{authidentity.HeaderVCSRepository}},
		"repeated is unset": {h: header("X-Tyk-Vcs-Repository", repo, "X-Tyk-Vcs-Repository", repo+"2")},
	} {
		got, invalid := FromHeader(c.h)
		assert.Equal(t, c.want, got, name)
		assert.Equal(t, c.invalid, invalid, name)
	}
}

func TestContext(t *testing.T) {
	_, ok := From(context.Background())
	assert.False(t, ok)
	want := Reference{Type: "git", Repository: "https://github.com/acme/shop"}
	got, ok := From(With(context.Background(), want))
	require.True(t, ok)
	assert.Equal(t, want, got)
}
