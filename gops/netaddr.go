package gops

import "net/netip"

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// isInternetAddr reports whether a is a global unicast address outside
// private (RFC 1918, ULA) and CGNAT ranges. Documentation, benchmark, 6to4,
// Teredo and NAT64 ranges count as internet on purpose: they are never LAN peers.
func isInternetAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a)
}

// isLocalAddr reports a unicast remote that is not internet: private,
// CGNAT (e.g. Tailscale) or link-local. Loopback is neither.
func isLocalAddr(a netip.Addr) bool {
	a = a.Unmap()
	return (a.IsGlobalUnicast() || a.IsLinkLocalUnicast()) && !isInternetAddr(a)
}

func countedRemote(a netip.Addr) bool { return isInternetAddr(a) || isLocalAddr(a) }
