// Package clientip finds the address a request came from when proxies stand in
// front of a server: the address of the connection, or the one that a trusted
// proxy names in X-Forwarded-For. A client can send that header too, so an
// entry counts only if a proxy that is believed has added it.
package clientip

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

// Setting is the environment variable that Parse reads the value of.
const Setting = "TRUSTED_PROXIES"

const header = "X-Forwarded-For"

// shared is the address space for carrier-grade NAT, which clusters also use
// for pods and nodes.
var shared = netip.MustParsePrefix("100.64.0.0/10")

// Resolver decides which proxies are believed. The zero value and nil are the
// default, as Parse("") returns it.
type Resolver struct {
	set     bool // the setting is made, so only trusted counts
	trusted []netip.Prefix
	warned  atomic.Int64 // when, in Unix nanoseconds
}

// Parse reads the setting: IP addresses and CIDR ranges with commas between
// them, or "none". Without a value, a sender with a private address is
// believed about the last address in the header, which it added itself. A list
// should name only proxies that add an address: "none" is right for one that
// only passes connections on, also if its address is private. A sender on a
// Unix socket is believed about the last address with every value.
func Parse(value string) (*Resolver, error) {
	value = strings.TrimSpace(value)
	r := &Resolver{set: value != ""}
	if value == "" || strings.EqualFold(value, "none") {
		return r, nil
	}
	for _, v := range strings.Split(value, ",") {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		p, err := ParseRange(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w; name only the proxies, or none on its own", Setting, err)
		}
		r.trusted = append(r.trusted, p)
	}
	if len(r.trusted) == 0 {
		return nil, fmt.Errorf("%s: %q names no proxy; use none to believe no proxy", Setting, value)
	}
	return r, nil
}

// The widest ranges a trusted proxy may be in. Wider ones hold much more than
// proxies, and two of /1 are every address.
const (
	minBitsIPv4 = 8
	minBitsIPv6 = 16
)

// ParseRange reads an IP address or a CIDR range of proxies to trust. It
// refuses a range that is too wide to hold only proxies.
func ParseRange(v string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(v)
	if addr, aerr := netip.ParseAddr(v); aerr == nil && addr.Zone() == "" {
		p, err = netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	if err != nil || p.Addr().Is4In6() {
		return netip.Prefix{}, fmt.Errorf("%q is no IP address or CIDR range", v)
	}
	least := minBitsIPv6
	if p.Addr().Is4() {
		least = minBitsIPv4
	}
	if p.Bits() < least {
		return netip.Prefix{}, fmt.Errorf("%q is too wide (at least /%d)", v, least)
	}
	return p.Masked(), nil
}

// String describes the value in effect, for the log.
func (r *Resolver) String() string {
	switch {
	case r == nil || !r.set:
		return "not set: proxies with a private address are believed about the last address in " + header
	case len(r.trusted) == 0:
		return "none: " + header + " is ignored"
	}
	list := make([]string, len(r.trusted))
	for i, p := range r.trusted {
		list[i] = p.String()
	}
	return strings.Join(list, ", ")
}

func private(a netip.Addr) bool {
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || shared.Contains(a)
}

func (r *Resolver) isTrusted(a netip.Addr) bool {
	if r == nil || !r.set {
		return private(a)
	}
	for _, p := range r.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Of returns the address that r came from. It is invalid only if the
// connection has none.
func (r *Resolver) Of(req *http.Request) netip.Addr {
	peer, _ := parse(req.RemoteAddr)
	list := entries{lines: req.Header.Values(header)}
	if len(list.lines) == 0 {
		return peer
	}
	// Whoever connects to a Unix socket is on this machine.
	local, _ := req.Context().Value(http.LocalAddrContextKey).(net.Addr)
	socket := !peer.IsValid() && local != nil && strings.HasPrefix(local.Network(), "unix")
	if !socket && !r.isTrusted(peer) {
		if r == nil || !r.set || len(r.trusted) > 0 {
			r.warn(peer, "the sender is not a trusted proxy, so its address counts as the client's")
		}
		return peer
	}
	entry, _ := list.last()
	last, ok := parse(entry)
	if !ok {
		return peer
	}
	if r == nil || !r.set || socket {
		if _, more := list.last(); more && private(last) {
			r.warn(peer, "the last address in the header is private and others come before it: if a proxy has it, everyone behind that proxy counts as one address")
		}
		return last
	}
	// From the nearest proxy to the first address that is not one.
	addr := last
	for n := 1; r.isTrusted(addr); n++ {
		if n == maxEntries {
			// Nobody has that many proxies, so a client that is in a trusted range
			// itself has made these up, but not the last one: its proxy added that.
			return last
		}
		entry, _ := list.last()
		next, ok := parse(entry)
		if !ok {
			break
		}
		addr = next
	}
	return addr
}

// maxEntries is how many addresses of the header are looked at, and maxLength how
// long one can be. The client decides how long the header is.
const (
	maxEntries = 32
	maxLength  = 100
)

// entries reads the header from its end, as far as asked: its lines are one list.
type entries struct {
	lines []string // not read yet
	line  string   // the rest of the one being read
	in    bool     // reading line
}

// last takes the last entry, and is false when there is none left.
func (e *entries) last() (string, bool) {
	if !e.in {
		if len(e.lines) == 0 {
			return "", false
		}
		e.line, e.lines, e.in = e.lines[len(e.lines)-1], e.lines[:len(e.lines)-1], true
	}
	i := strings.LastIndexByte(e.line, ',')
	entry := e.line[i+1:]
	if e.in = i >= 0; e.in {
		e.line = e.line[:i]
	}
	return entry, true
}

// parse reads an address with or without a port.
func parse(s string) (netip.Addr, bool) {
	if s = strings.TrimSpace(s); len(s) > maxLength {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
	if err != nil {
		ap, err := netip.ParseAddrPort(s)
		if err != nil {
			return netip.Addr{}, false
		}
		a = ap.Addr()
	}
	return a.Unmap().WithZone(""), true
}

// warn logs at most once an hour. It names the sender of the connection, never
// an address from the header.
func (r *Resolver) warn(peer netip.Addr, why string) {
	if r == nil {
		return
	}
	now, last := time.Now().UnixNano(), r.warned.Load()
	if last != 0 && now-last < int64(time.Hour) || !r.warned.CompareAndSwap(last, now) {
		return
	}
	log.Warn().Str("sender", peer.String()).Msgf("A request came with %s, but %s. If the request came through your proxy or load balancer, set %s to the addresses of all your proxies that add the client's address to the header, or to none if they only pass connections on.", header, why, Setting)
}

// Install has gin's ClientIP return the resolver's address on every route of
// engine. It has to come before any other middleware. Handlers see that
// address alone in X-Forwarded-For.
func (r *Resolver) Install(engine *gin.Engine) error {
	// ClientIP then reads the header that the middleware wrote.
	engine.RemoteIPHeaders = []string{header}
	if err := engine.SetTrustedProxies([]string{"0.0.0.0/0", "::/0"}); err != nil {
		return err
	}
	engine.Use(func(c *gin.Context) {
		if addr := r.Of(c.Request); addr.IsValid() {
			c.Request.Header.Set(header, addr.String())
		} else {
			c.Request.Header.Del(header)
		}
	})
	return nil
}

type key struct{}

// Middleware keeps the resolver's address for FromRequest, and leaves the
// request's headers as they are. own names the client's address on a request
// that the server has sent to itself.
func (r *Resolver) Middleware(own func(*http.Request) (netip.Addr, bool)) gin.HandlerFunc {
	if r == nil {
		r = new(Resolver)
	}
	return func(c *gin.Context) {
		addr, ok := own(c.Request)
		if !ok {
			addr = r.Of(c.Request)
		}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), key{}, addr))
	}
}

// FromRequest is the address that Middleware kept, or else the connection's.
func FromRequest(req *http.Request) string {
	addr, ok := req.Context().Value(key{}).(netip.Addr)
	if !ok {
		addr, _ = parse(req.RemoteAddr)
	}
	if !addr.IsValid() {
		return ""
	}
	return addr.String()
}
