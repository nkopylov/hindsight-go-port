package webhooks

import "strings"

// inetAton is glibc inet_aton (the production libc): one to four parts, each strtoul base 0
// (0x hex, leading-0 octal, else decimal), every part but the last at most 0xff, the last filling
// the remaining bytes, and anything after the address only if it starts with ASCII whitespace.
func inetAton(s string) ([4]byte, bool) {
	var out [4]byte
	if strings.IndexByte(s, 0) >= 0 {
		return out, false
	}
	var parts [3]uint64
	n, i := 0, 0
	var val uint64
	for {
		if i >= len(s) || !isDecDigit(s[i]) {
			return out, false
		}
		v, next, ok := strtoul0(s, i)
		if !ok {
			return out, false
		}
		val, i = v, next
		if i < len(s) && s[i] == '.' {
			if n > 2 || val > 0xff {
				return out, false
			}
			parts[n] = val
			n++
			i++
			continue
		}
		break
	}
	if i < len(s) && !isCSpace(s[i]) {
		return out, false
	}
	limit := [4]uint64{0xffffffff, 0xffffff, 0xffff, 0xff}
	if val > limit[n] {
		return out, false
	}
	x := uint32(val)
	for k := range n {
		x |= uint32(parts[k]) << (24 - 8*k)
	}
	out[0], out[1], out[2], out[3] = byte(x>>24), byte(x>>16), byte(x>>8), byte(x)
	return out, true
}

// strtoul0 parses s[i:] (starting at a digit) like strtoul(..., 0) and returns the value, the end
// index and false on overflow past 0xffffffff.
func strtoul0(s string, i int) (uint64, int, bool) {
	base := uint64(10)
	if s[i] == '0' {
		base = 8
		if i+2 < len(s) && (s[i+1] == 'x' || s[i+1] == 'X') && isHexDigit(s[i+2]) {
			base, i = 16, i+2
		}
	}
	var v uint64
	overflow := false
	for ; i < len(s); i++ {
		d, ok := digitValue(s[i])
		if !ok || d >= base {
			break
		}
		if !overflow {
			v = v*base + d
			if v > 0xffffffff {
				overflow = true
			}
		}
	}
	return v, i, !overflow
}

func digitValue(c byte) (uint64, bool) {
	switch {
	case '0' <= c && c <= '9':
		return uint64(c - '0'), true
	case 'a' <= c && c <= 'f':
		return uint64(c-'a') + 10, true
	case 'A' <= c && c <= 'F':
		return uint64(c-'A') + 10, true
	}
	return 0, false
}

func isDecDigit(c byte) bool { return '0' <= c && c <= '9' }

func isCSpace(c byte) bool { return c == ' ' || c >= '\t' && c <= '\r' }
