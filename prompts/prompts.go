// Package prompts embeds the prompt texts tools/prompts/extract.py evaluated from the reference
// wheel (09 §5.1). The files are generated; never edit them by hand.
package prompts

import (
	"embed"
	"fmt"
)

//go:embed manifest.lock.json retain/*.txt consolidation/*.txt reflect/*.txt delta/*.txt
//go:embed reflect/tools/mm1-obs1-rec1-exp1-doc0-lang0-ready0-dir0.json reflect/tools/mm1-obs1-rec1-exp1-doc0-lang0-ready1-dir0.json
var FS embed.FS

// Text returns prompts/<id>.txt. An id that is not embedded is a programming error.
func Text(id string) string {
	b, err := FS.ReadFile(id + ".txt")
	if err != nil {
		panic(fmt.Sprintf("prompts: %s is not embedded: %v", id, err))
	}
	return string(b)
}
