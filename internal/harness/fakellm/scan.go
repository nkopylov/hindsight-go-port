package fakellm

import (
	"regexp"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var outlineTurn = regexp.MustCompile(`(?m)^#(\d+) [A-Z].* \d+c \| `)

// scanAnswer cuts an outline into pieces of six turns, and relates new turns to the first two and
// the last of the earlier ones.
func scanAnswer(req *chatRequest, k kind) obj {
	turns := outlineTurn.FindAllStringSubmatch(req.first("user"), -1)
	picked := []any{}
	for i, m := range turns {
		if k == kindSplit && i%6 == 0 || k == kindRelate && (i < 2 || i == len(turns)-1) {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			picked = append(picked, id)
		}
	}
	out := pyjson.NewOrderedMap()
	if k == kindSplit {
		out.Set("starts", picked)
	} else {
		out.Set("turns", picked)
	}
	return out
}
