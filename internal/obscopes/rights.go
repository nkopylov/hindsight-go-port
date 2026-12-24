package obscopes

import "strings"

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
	var list [][]string
	switch v := scopes.(type) {
	case nil, string:
	case [][]string:
		list = v
	case []any:
		for _, sc := range v {
			one := []string{}
			all, _ := sc.([]any)
			for _, t := range all {
				tag, _ := t.(string)
				one = append(one, tag)
			}
			list = append(list, one)
		}
	default:
		return w.CheckWrite(nil, "observations")
	}
	for _, all := range list {
		var literal []string
		for _, tag := range all {
			if !strings.Contains(tag, "*") {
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
