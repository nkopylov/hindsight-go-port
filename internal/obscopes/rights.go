package obscopes

import (
	"strings"
)

// A Writer says which tags a caller may write.
type Writer interface {
	CheckWrite(tags []string, what string) error
}

// CheckWrite refuses observation scopes that would write observations outside w's tags; "shared" writes untagged ones.
// A pattern only picks tags the memory itself carries, which are checked on their own.
func CheckWrite(w Writer, scopes any) error {
	if scopes == "shared" {
		return w.CheckWrite(nil, "observations")
	}
	list, _ := scopes.([]any)
	for _, sc := range list {
		all, _ := sc.([]any)
		var literal []string
		for _, t := range all {
			if tag, _ := t.(string); !strings.Contains(tag, "*") {
				literal = append(literal, tag)
			}
		}
		if len(literal) > 0 || len(all) == 0 {
			if err := w.CheckWrite(literal, "observations"); err != nil {
				return err
			}
		}
	}
	return nil
}
