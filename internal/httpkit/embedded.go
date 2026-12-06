package httpkit

import (
	"encoding/binary"
	"net/netip"
)

var (
	nat64 = netip.MustParsePrefix("64:ff9b::/96")

	nat64Local = netip.MustParsePrefix("64:ff9b:1::/48")

	sixToFour = netip.MustParsePrefix("2002::/16")

	teredo = netip.MustParsePrefix("2001::/32")

	v4Compatible = netip.MustParsePrefix("::/96")
)

var nat64Layouts = [][4]int{{12, 13, 14, 15}, {9, 10, 11, 12}, {7, 9, 10, 11}, {6, 7, 9, 10}}

func localNAT64(b [16]byte) netip.Addr {
	var notPublic netip.Addr
	for _, l := range nat64Layouts {
		v4 := netip.AddrFrom4([4]byte{b[l[0]], b[l[1]], b[l[2]], b[l[3]]})
		if v4.IsUnspecified() {
			continue
		}
		if IsSelfAddr(v4) || IsInternalAddr(v4) {
			return v4
		}
		if !notPublic.IsValid() && !IsPublicAddr(v4) {
			notPublic = v4
		}
	}
	if notPublic.IsValid() {
		return notPublic
	}
	return netip.AddrFrom4([4]byte(b[12:16]))
}

// EffectiveAddr is the address a connection to ip ends up at, which the
// address checks here judge: ip itself, or the IPv4 address inside it
// when it is IPv4-mapped, IPv4-compatible, NAT64, 6to4 or Teredo. So
// 64:ff9b::7f00:1 and 2002:7f00:1:: are judged as 127.0.0.1, and one
// that carries a public IPv4 address stays allowed. A local-use NAT64
// address is judged by the worst of its possible readings (localNAT64).
func EffectiveAddr(ip netip.Addr) netip.Addr {
	ip = ip.Unmap().WithZone("")
	if !ip.Is6() {
		return ip
	}
	b := ip.As16()
	switch {
	case nat64.Contains(ip):
		return netip.AddrFrom4([4]byte(b[12:16]))
	case nat64Local.Contains(ip):
		return localNAT64(b)
	case sixToFour.Contains(ip):
		return netip.AddrFrom4([4]byte(b[2:6]))
	case teredo.Contains(ip):
		var v4 [4]byte
		binary.BigEndian.PutUint32(v4[:], ^binary.BigEndian.Uint32(b[12:16]))
		return netip.AddrFrom4(v4)
	case v4Compatible.Contains(ip) && !ip.IsUnspecified() && !ip.IsLoopback():
		return netip.AddrFrom4([4]byte(b[12:16]))
	}
	return ip
}
