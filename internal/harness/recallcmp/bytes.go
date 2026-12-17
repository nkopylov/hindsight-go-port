package recallcmp

import (
	"math"
	"strconv"
)

// BytesEqualNormalized compares two JSON texts byte for byte, except that a number token of b may
// differ from the number token of a at the same place when both parse as floats within tol (the
// number of a then stands in for it), or when it is the value of a key in anyNumber (the last
// segment of a volatile path). Key order, string bytes and every other token must be equal.
func BytesEqualNormalized(a, b []byte, tol float64, anyNumber map[string]bool) bool {
	return bytesEqualNormalized(a, b, tol, 0, anyNumber)
}

// bytesEqualNormalized is BytesEqualNormalized that also accepts numbers within scoresTol when they are
// members of an object under the key "scores".
func bytesEqualNormalized(a, b []byte, tol, scoresTol float64, anyNumber map[string]bool) bool {
	i, j := 0, 0
	lastKey := ""
	var parents []string
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == '"' && b[j] == '"':
			ei, ej := stringEnd(a, i), stringEnd(b, j)
			if ei < 0 || ej < 0 || string(a[i:ei]) != string(b[j:ej]) {
				return false
			}
			lastKey = string(a[i+1 : ei-1])
			i, j = ei, ej
		case isNumStart(a[i]) && isNumStart(b[j]):
			ei, ej := numberEnd(a, i), numberEnd(b, j)
			ta, tb := string(a[i:ei]), string(b[j:ej])
			inScores := len(parents) > 0 && parents[len(parents)-1] == "scores"
			if ta != tb && !anyNumber[lastKey] && !floatsClose(ta, tb, tol) && !(inScores && floatsClose(ta, tb, scoresTol)) {
				return false
			}
			i, j = ei, ej
		default:
			if a[i] != b[j] {
				return false
			}
			switch a[i] {
			case '{':
				parents = append(parents, lastKey)
			case '}':
				if len(parents) > 0 {
					parents = parents[:len(parents)-1]
				}
			}
			i++
			j++
		}
	}
	return i == len(a) && j == len(b)
}

func isNumStart(c byte) bool { return c == '-' || c >= '0' && c <= '9' }

func stringEnd(s []byte, i int) int {
	for k := i + 1; k < len(s); k++ {
		switch s[k] {
		case '\\':
			k++
		case '"':
			return k + 1
		}
	}
	return -1
}

func numberEnd(s []byte, i int) int {
	k := i
	for k < len(s) {
		c := s[k]
		if c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E' || c >= '0' && c <= '9' {
			k++
			continue
		}
		break
	}
	return k
}

func isFloatLiteral(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '.' || c == 'e' || c == 'E' {
			return true
		}
	}
	return false
}

func floatsClose(a, b string, tol float64) bool {
	if !isFloatLiteral(a) || !isFloatLiteral(b) {
		return false
	}
	x, err1 := strconv.ParseFloat(a, 64)
	y, err2 := strconv.ParseFloat(b, 64)
	return err1 == nil && err2 == nil && math.Abs(x-y) <= tol
}
