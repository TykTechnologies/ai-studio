package proxy

import (
	"net/http"
	"net/netip"

	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
)

// hdrInternalClientAddress carries the client's address across the loopback
// hop, whose own connection comes from the gateway. It is trusted only with
// the hop token (IsInternalHop) and never leaves for a vendor or a plugin
// (stripLoopbackMarkers).
const hdrInternalClientAddress = "X-Tyk-Internal-Client-Address"

// LoopbackClientAddress is the address of the client that r is served for, if
// r is the gateway's own loopback request (for clientip's Middleware).
func LoopbackClientAddress(r *http.Request) (netip.Addr, bool) {
	if !IsInternalHop(r) {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(r.Header.Get(hdrInternalClientAddress))
	return addr, err == nil
}

// setLoopbackClientAddress puts the address that r came from into the headers
// of a loopback request made for it.
func setLoopbackClientAddress(r *http.Request, h http.Header) {
	if addr := clientip.FromRequest(r); addr != "" {
		h.Set(hdrInternalClientAddress, addr)
	}
}
