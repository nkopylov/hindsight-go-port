package pyfmt

import "strings"

// EscapeForPrompt doubles every lone '{' and lone '}' (one not next to a brace of the same kind),
// so text survives Format unchanged. Runs of two or more braces stay as they are: "{{y}}" later
// formats to "{y}", and "{{{c}}}" makes Format raise KeyError 'c'.
func EscapeForPrompt(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		c := text[i]
		if c != '{' && c != '}' {
			b.WriteByte(c)
			i++
			continue
		}
		j := i
		for j < len(text) && text[j] == c {
			j++
		}
		if j-i == 1 {
			b.WriteByte(c)
		}
		b.WriteString(text[i:j])
		i = j
	}
	return b.String()
}
