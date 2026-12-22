package markitdown

import (
	"errors"
	"path"
	"strings"
)

func convertEpub(j *job, f file) (string, error) {
	a, err := j.openArchive(f.data)
	if err != nil {
		return "", err
	}
	defer a.close()
	parse := func(name string) (*xmlNode, error) {
		data, err := a.read(name)
		if err != nil {
			return nil, err
		}
		return parseXML(j, data, false)
	}
	container, err := parse("META-INF/container.xml")
	if err != nil {
		return "", err
	}
	roots := container.descendants("rootfile")
	if len(roots) == 0 {
		return "", errors.New("the EPUB names no package document")
	}
	opfPath := roots[0].attr("full-path")
	opf, err := parse(opfPath)
	if err != nil {
		return "", err
	}

	var meta []string
	for _, m := range [][2]string{{"Title", "dc:title"}, {"Authors", "dc:creator"}, {"Language", "dc:language"},
		{"Publisher", "dc:publisher"}, {"Date", "dc:date"}, {"Description", "dc:description"}, {"Identifier", "dc:identifier"}} {
		var values []string
		for _, n := range opf.descendants(m[1]) {
			if s := strip(n.allText()); s != "" {
				values = append(values, s)
			}
		}
		if len(values) > 0 && m[0] != "Authors" {
			values = values[:1]
		}
		if len(values) > 0 {
			meta = append(meta, "**"+m[0]+":** "+strings.Join(values, ", "))
		}
	}
	out := []string{strings.Join(meta, "\n")}

	manifest := map[string]string{}
	for _, n := range opf.descendants("item") {
		manifest[n.attr("id")] = n.attr("href")
	}
	base := ""
	if i := strings.LastIndexByte(opfPath, '/'); i >= 0 {
		base = opfPath[:i]
	}
	for _, n := range opf.descendants("itemref") {
		href, ok := manifest[n.attr("idref")]
		if !ok {
			continue
		}
		name := path.Join(base, unquote(href))
		if !a.has(name) {
			name = path.Join(base, href)
		}
		if !a.has(name) {
			continue
		}
		data, err := a.read(name)
		if err != nil {
			return "", err
		}
		s, err := convertHTML(j, file{data: data})
		if err != nil {
			return "", err
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n\n"), nil
}
