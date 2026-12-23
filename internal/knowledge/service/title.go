package service

import (
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// openingTitleWords is how many of its first words a text without a telling file name takes as its title.
const openingTitleWords = 40

var uuidRe = pyre.MustCompile(`[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}`)

// genericNameWords are what cameras, recorders and exporters name files.
const genericNameWords = " img image images dsc dscn dscf pxl mvimg vid video videos mov clip photo pic picture frame scan " +
	"screenshot screen recording rec audio sound track file untitled copy final new export output "

// pathName is PurePosixPath(path).name.
func pathName(path string) string {
	name := ""
	for _, part := range strings.Split(path, "/") {
		if part != "" && part != "." {
			name = part
		}
	}
	return name
}

// splitName is the stem and suffix of a pathName.
func splitName(name string) (stem, suffix string) {
	if i := strings.LastIndexByte(name, '.'); i > 0 && i < len(name)-1 {
		return name[:i], name[i:]
	}
	return name, ""
}

func isHexString(s string) bool {
	return len(s) >= 8 && strings.Trim(s, "0123456789abcdefABCDEF") == ""
}

// isHash reports 8 or more hex characters whose letters and digits alternate more than once.
func isHash(token string) bool {
	if !isHexString(token) {
		return false
	}
	changes := 0
	for i := 1; i < len(token); i++ {
		if isASCIIDigit(token[i]) != isASCIIDigit(token[i-1]) {
			changes++
		}
	}
	return changes >= 2
}

func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

// titleHint is the file name as a title, nil when it says nothing about the content: an id, a number, a hash or a
// camera's name.
func titleHint(d *kb.Document) *string {
	name := deref(d.Filename)
	if name == "" || name == d.ID+".md" {
		return nil
	}
	stem, _ := splitName(pathName(name))
	tokens := strings.FieldsFunc(uuidRe.Sub(stem, 0, func(*pyre.Match) string { return " " }), func(r rune) bool { return !pyre.IsWord(r) || r == '_' })
	for _, token := range tokens {
		if isHash(token) {
			continue
		}
		for _, word := range strings.FieldsFunc(token, pyre.IsDigit) {
			if pyfmt.Len(word) >= 3 && !strings.Contains(genericNameWords, " "+pyfmt.Lower(word)+" ") && !isHexString(word) {
				title := pyfmt.Strip(spaced(stem))
				return &title
			}
		}
	}
	return nil
}

// spaced is s with every run of "_" and "-" turned into one space.
func spaced(s string) string {
	var b strings.Builder
	inRun := false
	for _, r := range s {
		sep := r == '_' || r == '-'
		if !sep {
			b.WriteRune(r)
		} else if !inRun {
			b.WriteByte(' ')
		}
		inRun = sep
	}
	return b.String()
}

// openingTitle is a text's first words.
func openingTitle(text string) string {
	words := pyfmt.Split(text)
	return strings.Join(words[:min(len(words), openingTitleWords)], " ")
}

// wholeTag compiles pattern to match a whole tag, as re.fullmatch does.
func wholeTag(pattern string) (*pyre.Regexp, error) {
	flags := ""
	if strings.HasPrefix(pattern, "(?") {
		if end := strings.IndexByte(pattern, ')'); end > 2 && strings.Trim(pattern[2:end], "aiLmsux") == "" {
			flags, pattern = pattern[:end+1], pattern[end+1:]
		}
	}
	return pyre.Compile(flags + `\A(?:` + pattern + `)\Z`)
}

// embeddedTags are the tags a media passage is embedded with: all but those exclude matches.
func embeddedTags(tags []string, exclude *pyre.Regexp) []string {
	if exclude == nil {
		return tags
	}
	kept := []string{}
	for _, t := range tags {
		if exclude.Search(t, 0) == nil {
			kept = append(kept, t)
		}
	}
	return kept
}

// mediaExtension is PassageDraft.extension.
func mediaExtension(mime string) string {
	switch mime {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "audio/mp4":
		return "m4a"
	case "":
		return "octet-stream"
	}
	return mime[strings.LastIndexByte(mime, '/')+1:]
}
