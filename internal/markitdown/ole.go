package markitdown

import (
	"encoding/binary"
	"errors"
	"unicode/utf16"
)

var (
	errOLE = errors.New("the OLE2 compound document is damaged")
	le     = binary.LittleEndian
)

// oleStream is the content of the first of the named streams an OLE2 file has.
func oleStream(data []byte, names ...string) ([]byte, error) {
	if len(data) < 512 {
		return nil, errOLE
	}
	shift, miniShift := uint(le.Uint16(data[30:])), uint(le.Uint16(data[32:]))
	if shift < 7 || shift > 16 || miniShift >= shift {
		return nil, errOLE
	}
	size := 1 << shift
	sector := func(n uint32) []byte {
		from := (int(n) + 1) << shift
		if n > 1<<30 || from >= len(data) {
			return nil
		}
		return data[from:min(len(data), from+size)]
	}
	numbers := func(b []byte) []uint32 {
		out := make([]uint32, len(b)/4)
		for i := range out {
			out[i] = le.Uint32(b[4*i:])
		}
		return out
	}
	limit := len(data)>>shift + 2
	index := numbers(data[76:512])
	for n, i := le.Uint32(data[68:]), 0; n < 0xfffffff0 && i < limit; i++ {
		s := numbers(sector(n))
		if len(s) == 0 {
			break
		}
		index, n = append(index, s[:len(s)-1]...), s[len(s)-1]
	}
	var fat []uint32
	for _, n := range index {
		if n < 0xfffffff0 {
			fat = append(fat, numbers(sector(n))...)
		}
	}
	chain := func(n uint32, table []uint32, read func(uint32) []byte, most int) []byte {
		var out []byte
		for i := 0; int(n) < len(table) && i <= len(table) && len(out) < most; i++ {
			out = append(out, read(n)...)
			n = table[n]
		}
		return out[:min(len(out), most)]
	}
	dir := chain(le.Uint32(data[48:]), fat, sector, len(data))
	if len(dir) < 128 {
		return nil, errOLE
	}
	for _, want := range names {
		for e := dir; len(e) >= 128; e = e[128:] {
			n := int(le.Uint16(e[64:]))
			if n < 2 || n > 64 || e[66] != 2 {
				continue
			}
			u := make([]uint16, n/2-1)
			for i := range u {
				u[i] = le.Uint16(e[2*i:])
			}
			if string(utf16.Decode(u)) != want {
				continue
			}
			start, length := le.Uint32(e[116:]), int(le.Uint32(e[120:]))
			if length >= int(le.Uint32(data[56:])) {
				return chain(start, fat, sector, min(length, len(data))), nil
			}
			mini := chain(le.Uint32(dir[116:]), fat, sector, len(data))
			table := numbers(chain(le.Uint32(data[60:]), fat, sector, len(data)))
			return chain(start, table, func(n uint32) []byte {
				from := min(len(mini), int(n)<<miniShift)
				return mini[from:min(len(mini), from+1<<miniShift)]
			}, length), nil
		}
	}
	return nil, errors.New("Can't find workbook in OLE2 compound document") //nolint:staticcheck // the reference's text
}
