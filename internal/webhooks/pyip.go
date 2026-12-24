package webhooks

import (
	"math/bits"
	"net/netip"
	"strconv"
	"strings"
)

// ParseIP is ipaddress.ip_address(s) for a string: an IPv4 dotted quad (no leading zeros) or an
// IPv6 address with an optional %scope. An IPv4-mapped IPv6 address stays IPv6 (Is4In6).
func ParseIP(s string) (netip.Addr, bool) {
	if v, ok := parseV4(s); ok {
		return netip.AddrFrom4(v), true
	}
	return parseV6Addr(s)
}

func parseV4(s string) ([4]byte, bool) {
	var out [4]byte
	if s == "" || strings.Contains(s, "/") {
		return out, false
	}
	octets := strings.Split(s, ".")
	if len(octets) != 4 {
		return out, false
	}
	for i, o := range octets {
		if o == "" || len(o) > 3 || !isASCIIDigits(o) {
			return out, false
		}
		if o != "0" && o[0] == '0' {
			return out, false
		}
		n, _ := strconv.Atoi(o)
		if n > 255 {
			return out, false
		}
		out[i] = byte(n)
	}
	return out, true
}

func parseV6Addr(s string) (netip.Addr, bool) {
	if strings.Contains(s, "/") {
		return netip.Addr{}, false
	}
	addr, scope, hasScope := strings.Cut(s, "%")
	if hasScope && (scope == "" || strings.Contains(scope, "%")) {
		return netip.Addr{}, false
	}
	b, ok := parseV6Int(addr)
	if !ok {
		return netip.Addr{}, false
	}
	a := netip.AddrFrom16(b)
	if hasScope {
		a = a.WithZone(scope)
	}
	return a, true
}

func parseV6Int(s string) ([16]byte, bool) {
	var out [16]byte
	if s == "" {
		return out, false
	}
	parts := strings.Split(s, ":")
	if len(parts) < 3 {
		return out, false
	}
	if last := parts[len(parts)-1]; strings.Contains(last, ".") {
		v4, ok := parseV4(last)
		if !ok {
			return out, false
		}
		parts = append(parts[:len(parts)-1],
			strconv.FormatUint(uint64(v4[0])<<8|uint64(v4[1]), 16),
			strconv.FormatUint(uint64(v4[2])<<8|uint64(v4[3]), 16))
	}
	if len(parts) > 9 {
		return out, false
	}
	skip := -1
	for i := 1; i < len(parts)-1; i++ {
		if parts[i] == "" {
			if skip >= 0 {
				return out, false
			}
			skip = i
		}
	}
	var hi, lo, skipped int
	if skip >= 0 {
		hi, lo = skip, len(parts)-skip-1
		if parts[0] == "" {
			if hi--; hi != 0 {
				return out, false
			}
		}
		if parts[len(parts)-1] == "" {
			if lo--; lo != 0 {
				return out, false
			}
		}
		if skipped = 8 - (hi + lo); skipped < 1 {
			return out, false
		}
	} else {
		if len(parts) != 8 || parts[0] == "" || parts[len(parts)-1] == "" {
			return out, false
		}
		hi = 8
	}
	hextets := make([]uint16, 0, 8)
	for i := range hi {
		h, ok := parseHextet(parts[i])
		if !ok {
			return out, false
		}
		hextets = append(hextets, h)
	}
	for range skipped {
		hextets = append(hextets, 0)
	}
	for i := len(parts) - lo; i < len(parts); i++ {
		h, ok := parseHextet(parts[i])
		if !ok {
			return out, false
		}
		hextets = append(hextets, h)
	}
	for i, h := range hextets {
		out[2*i], out[2*i+1] = byte(h>>8), byte(h)
	}
	return out, true
}

func parseHextet(s string) (uint16, bool) {
	if s == "" || len(s) > 4 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if !isHexDigit(s[i]) {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 16, 16)
	return uint16(n), err == nil
}

func isHexDigit(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// pyIPString is str(ip): dotted quad for IPv4; for IPv6 lowercase hextets with the longest run
// (first on ties, length > 1) of zero hextets compressed to "::", dotted only when IPv4-mapped, plus "%scope".
func pyIPString(a netip.Addr) string {
	if a.Is4() || a.Is4In6() {
		return a.String()
	}
	b := a.As16()
	hextets := make([]string, 8)
	bestStart, bestLen, start, n := -1, 0, -1, 0
	for i := range 8 {
		h := uint16(b[2*i])<<8 | uint16(b[2*i+1])
		hextets[i] = strconv.FormatUint(uint64(h), 16)
		if h == 0 {
			n++
			if start == -1 {
				start = i
			}
			if n > bestLen {
				bestLen, bestStart = n, start
			}
		} else {
			n, start = 0, -1
		}
	}
	if bestLen > 1 {
		end := bestStart + bestLen
		out := append([]string{}, hextets[:bestStart]...)
		out = append(out, "")
		if end == 8 {
			out = append(out, "")
		}
		out = append(out, hextets[end:]...)
		if bestStart == 0 {
			out = append([]string{""}, out...)
		}
		hextets = out
	}
	s := strings.Join(hextets, ":")
	if z := a.Zone(); z != "" {
		s += "%" + z
	}
	return s
}

// pyNet is an ipaddress.IPv4Network or IPv6Network: membership compares the address bits only
// (an IPv6 scope is ignored), and never across versions.
type pyNet struct {
	addr   netip.Addr // network address; keeps its scope when no host bits were masked
	prefix int
}

func (n pyNet) contains(ip netip.Addr) bool {
	if n.addr.Is4() != ip.Is4() {
		return false
	}
	return netip.PrefixFrom(n.addr.WithZone(""), n.prefix).Contains(ip.WithZone(""))
}

func (n pyNet) String() string { return pyIPString(n.addr) + "/" + strconv.Itoa(n.prefix) }

// parsePyNetwork is ipaddress.ip_network(s, strict=False).
func parsePyNetwork(s string) (pyNet, bool) {
	if n, ok := parseV4Network(s); ok {
		return n, true
	}
	return parseV6Network(s)
}

func splitNetmask(s string) (addr, mask string, hasMask, ok bool) {
	parts := strings.Split(s, "/")
	switch len(parts) {
	case 1:
		return parts[0], "", false, true
	case 2:
		return parts[0], parts[1], true, true
	}
	return "", "", false, false
}

func parseV4Network(s string) (pyNet, bool) {
	addrStr, mask, hasMask, ok := splitNetmask(s)
	if !ok {
		return pyNet{}, false
	}
	v4, ok := parseV4(addrStr)
	if !ok {
		return pyNet{}, false
	}
	prefix := 32
	if hasMask {
		if prefix, ok = prefixFromString(mask, 32); !ok {
			if prefix, ok = v4PrefixFromIPString(mask); !ok {
				return pyNet{}, false
			}
		}
	}
	p := netip.PrefixFrom(netip.AddrFrom4(v4), prefix)
	return pyNet{addr: p.Masked().Addr(), prefix: prefix}, true
}

func parseV6Network(s string) (pyNet, bool) {
	addrStr, mask, hasMask, ok := splitNetmask(s)
	if !ok {
		return pyNet{}, false
	}
	a, ok := parseV6Addr(addrStr)
	if !ok {
		return pyNet{}, false
	}
	prefix := 128
	if hasMask {
		if prefix, ok = prefixFromString(mask, 128); !ok {
			return pyNet{}, false
		}
	}
	masked := netip.PrefixFrom(a.WithZone(""), prefix).Masked().Addr()
	if masked != a.WithZone("") {
		return pyNet{addr: masked, prefix: prefix}, true
	}
	return pyNet{addr: a, prefix: prefix}, true
}

func prefixFromString(s string, maxLen int) (int, bool) {
	if !isASCIIDigits(s) {
		return 0, false
	}
	t := strings.TrimLeft(s, "0")
	if len(t) > 3 {
		return 0, false
	}
	n := 0
	if t != "" {
		n, _ = strconv.Atoi(t)
	}
	return n, n <= maxLen
}

func v4PrefixFromIPString(s string) (int, bool) {
	v4, ok := parseV4(s)
	if !ok {
		return 0, false
	}
	x := uint32(v4[0])<<24 | uint32(v4[1])<<16 | uint32(v4[2])<<8 | uint32(v4[3])
	if p, ok := prefixFromMask(x); ok {
		return p, true
	}
	return prefixFromMask(^x)
}

func prefixFromMask(x uint32) (int, bool) {
	tz := bits.TrailingZeros32(x)
	prefix := 32 - tz
	if prefix == 0 {
		return 0, true
	}
	return prefix, x>>tz == uint32(1<<prefix-1)
}
