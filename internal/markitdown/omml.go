package markitdown

import (
	"errors"
	"strings"
)

var errFormula = errors.New("unsupported formula")

// formulasToLaTeX replaces the formulas of a Word document part with text; if one of them cannot
// be converted, none is, as in the reference.
func formulasToLaTeX(root *xmlNode) {
	type swap struct{ old, new *xmlNode }
	var swaps []swap
	ok := func() (ok bool) {
		defer func() {
			if r := recover(); r != nil {
				if r != any(errFormula) {
					panic(r)
				}
				ok = false
			}
		}()
		run := func(n *xmlNode, quote string) *xmlNode {
			t := &xmlNode{prefix: "w", name: "t", kids: []*xmlNode{{text: quote + formula(n) + quote}}}
			return &xmlNode{prefix: "w", name: "r", kids: []*xmlNode{t}}
		}
		inside := map[*xmlNode]bool{}
		for _, para := range root.descendants("m:oMathPara") {
			p := &xmlNode{prefix: "w", name: "p"}
			for _, m := range para.descendants("m:oMath") {
				inside[m] = true
				p.kids = append(p.kids, run(m, "$$"))
			}
			swaps = append(swaps, swap{para, p})
		}
		for _, m := range root.descendants("m:oMath") {
			if !inside[m] {
				swaps = append(swaps, swap{m, run(m, "$")})
			}
		}
		return true
	}()
	if !ok {
		return
	}
	for _, s := range swaps {
		for i, k := range s.old.parent.kids {
			if k == s.old {
				s.old.parent.kids[i] = s.new
			}
		}
	}
}

// term is a converted child of a formula element; props is set for the ...Pr elements.
type term struct {
	name, text string
	props      *xmlNode
}

func formula(n *xmlNode) string {
	var b strings.Builder
	for _, t := range terms(n) {
		b.WriteString(t.text)
	}
	return b.String()
}

func terms(n *xmlNode) []term {
	var out []term
	for _, c := range n.kids {
		if c.prefix != "m" {
			continue
		}
		if s, ok := formulaPart(c); ok {
			out = append(out, term{c.name, s, nil})
		} else if strings.HasSuffix(c.name, "Pr") {
			out = append(out, term{c.name, strings.Repeat(`\\`, len(c.children("m:brk"))), c})
		}
	}
	return out
}

// named is the last child term of that name, which must be there.
func named(ts []term, name string) term {
	for i := len(ts) - 1; i >= 0; i-- {
		if ts[i].name == name {
			return ts[i]
		}
	}
	panic(errFormula)
}

func textOf(ts []term, name string) string {
	for _, t := range ts {
		if t.name == name {
			return named(ts, name).text
		}
	}
	return "None"
}

// prop is the value of a setting in a ...Pr element.
func (t term) prop(name string) (string, bool) {
	v := t.props.children("m:" + name)
	if len(v) == 0 {
		return "", false
	}
	return v[len(v)-1].lookup("val")
}

func latexMark(t term, fallback string) string {
	if c, ok := t.prop("chr"); ok && latexMarks[c] != "" {
		return latexMarks[c]
	}
	return fallback
}

func escapeLaTeX(s string) string {
	var b strings.Builder
	last := rune(0)
	for _, c := range strings.ReplaceAll(s, `\\`, `\`) {
		if strings.ContainsRune("{}_^#&$%~", c) && last != '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
		last = c
	}
	return b.String()
}

func delimiter(t term, name, fallback string) string {
	c, ok := t.prop(name)
	if !ok {
		c = fallback
	}
	if c == "" {
		return "."
	}
	if r := []rune(c); len(r) == 1 && latexSymbols[r[0]] != "" {
		c = latexSymbols[r[0]]
	}
	return escapeLaTeX(c)
}

func formulaPart(n *xmlNode) (string, bool) {
	only := func(name string) []string {
		var out []string
		for _, t := range terms(n) {
			if t.name == name {
				out = append(out, t.text)
			}
		}
		return out
	}
	switch n.name {
	case "box", "sSub", "sSup", "sSubSup", "num", "den", "deg", "e":
		return formula(n), true
	case "r":
		var b strings.Builder
		if t := n.child("m:t"); t != nil && len(t.kids) > 0 {
			for _, c := range t.kids[0].text {
				if s, ok := latexSymbols[c]; ok {
					b.WriteString(s)
				} else {
					b.WriteRune(c)
				}
			}
		}
		return escapeLaTeX(b.String()), true
	case "sub":
		return "_{" + formula(n) + "}", true
	case "sup":
		return "^{" + formula(n) + "}", true
	case "acc":
		ts := terms(n)
		return latexMark(named(ts, "accPr"), `\hat`) + "{" + named(ts, "e").text + "}", true
	case "groupChr":
		ts := terms(n)
		pr := named(ts, "groupChrPr")
		return pr.text + latexMark(pr, `\underbrace`) + "{" + named(ts, "e").text + "}", true
	case "bar":
		ts := terms(n)
		pr := named(ts, "barPr")
		line := `\overline`
		if p, _ := pr.prop("pos"); p == "bot" {
			line = `\underline`
		}
		return pr.text + line + "{" + named(ts, "e").text + "}", true
	case "d":
		ts := terms(n)
		pr := named(ts, "dPr")
		return pr.text + `\left` + delimiter(pr, "begChr", "(") + named(ts, "e").text + `\right` + delimiter(pr, "endChr", ")"), true
	case "f":
		ts := terms(n)
		pr := named(ts, "fPr")
		num, den := textOf(ts, "num"), textOf(ts, "den")
		s := `\frac{` + num + "}{" + den + "}"
		switch kind, _ := pr.prop("type"); kind {
		case "skw":
			s = "^{" + num + "}/_{" + den + "}"
		case "noBar":
			s = `\genfrac{}{}{0pt}{}{` + num + "}{" + den + "}"
		case "lin":
			s = "{" + num + "}/{" + den + "}"
		}
		return pr.text + s, true
	case "func":
		ts := terms(n)
		return strings.ReplaceAll(named(ts, "fName").text, "{fe}", named(ts, "e").text), true
	case "fName":
		return functionName(n), true
	case "rad":
		ts := terms(n)
		for _, t := range ts {
			if t.name == "deg" && t.text != "" {
				return `\sqrt[` + t.text + "]{" + textOf(ts, "e") + "}", true
			}
		}
		return `\sqrt{` + textOf(ts, "e") + "}", true
	case "eqArr":
		return `\begin{array}{c}` + strings.Join(only("e"), `\\`) + `\end{array}`, true
	case "limLow":
		ts := terms(n)
		e := named(ts, "e").text
		if e != "lim" && e != "max" && e != "min" {
			panic(errFormula)
		}
		return `\` + e + "_{" + textOf(ts, "lim") + "}", true
	case "limUpp":
		ts := terms(n)
		return `\overset{` + textOf(ts, "lim") + "}{" + textOf(ts, "e") + "}", true
	case "lim":
		return strings.ReplaceAll(formula(n), `\rightarrow`, `\to`), true
	case "m":
		return `\begin{matrix}` + strings.Join(only("mr"), `\\`) + `\end{matrix}`, true
	case "mr":
		return strings.Join(only("e"), "&"), true
	case "nary":
		operator, rest := "", ""
		for _, t := range terms(n) {
			switch {
			case t.name == "naryPr":
				c, ok := t.prop("chr")
				if !ok {
					panic(errFormula)
				}
				if operator = c; latexOperators[c] != "" {
					operator = latexOperators[c]
				}
			case t.props != nil:
				panic(errFormula)
			default:
				rest += t.text
			}
		}
		return operator + rest, true
	}
	return "", false
}

func functionName(n *xmlNode) string {
	out, name := "", ""
	flush := func() {
		if latexFunctions[name] {
			out += `\` + name + "({fe})"
		} else if name != "" {
			out += `\operatorname{` + name + "}({fe})"
		}
		name = ""
	}
	pending := false
	for _, t := range terms(n) {
		if t.props != nil {
			panic(errFormula)
		}
		if t.name == "r" {
			name += t.text
			pending = true
			continue
		}
		flush()
		pending = false
		out += t.text
	}
	if pending && name == "" {
		out += `\operatorname{}({fe})`
	}
	flush()
	if !strings.Contains(out, "{fe}") {
		out += "{fe}"
	}
	return out
}
