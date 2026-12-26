// Package visitor tells who asks.
package visitor

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

const networkBits = 64

// Visitor is somebody on the other side of the connection.
type Visitor struct {
	// Address is the network address.
	Address string
	// Network is the address, or with IPv6 the whole network, because one visitor has all of it.
	Network string
	// Shared is set when the address belongs to a proxy that says nothing about who came through it.
	Shared bool
}

// Of looks at a request. Behind a proxy the visitor is the last address that the proxy wrote down. Whoever is on this
// side of the proxy may lie about it.
func Of(request *http.Request) Visitor {
	host, _, err := net.SplitHostPort(request.RemoteAddr)
	if err != nil {
		host = request.RemoteAddr
	}

	peer, err := netip.ParseAddr(host)
	if err != nil {
		return Visitor{Address: host, Network: host, Shared: true}
	}

	peer = peer.WithZone("").Unmap()
	if !peer.IsLoopback() && !peer.IsPrivate() {
		return visitor(peer)
	}

	came := request.Header.Values("X-Forwarded-For")
	if len(came) == 0 {
		return Visitor{Address: peer.String(), Network: peer.String(), Shared: true}
	}

	last := came[len(came)-1]

	address, err := netip.ParseAddr(strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:]))
	if err != nil {
		return Visitor{Address: peer.String(), Network: peer.String(), Shared: true}
	}

	return visitor(address.WithZone("").Unmap())
}

func visitor(address netip.Addr) Visitor {
	found := Visitor{Address: address.String(), Network: address.String()}

	if address.Is6() {
		if network, err := address.Prefix(networkBits); err == nil {
			found.Network = network.String()
		}
	}

	return found
}
