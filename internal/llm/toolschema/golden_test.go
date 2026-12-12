package toolschema

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func toolTurns(tools []Tool) string {
	free := ToolChoice{Mode: ToolChoiceRequired}
	held := must(ResponseSchema(tools, free))
	named := pyjson.NewOrderedMap()
	for _, tool := range tools {
		name := get(function(tool), "name").(string)
		c := ToolChoice{Mode: ToolChoiceNamed, FunctionName: name}
		named.Set(name, object(
			"schema", must(ResponseSchema(tools, c)).Schema,
			"request", must(TurnRequest(tools, c, false)),
			"request_as_call", must(TurnRequest(tools, c, true)),
		))
	}
	obj := object(
		"declarations", Declarations(tools),
		"free", object("name", held.Name, "schema", held.Schema,
			"request", must(TurnRequest(tools, free, false)), "request_as_call", must(TurnRequest(tools, free, true))),
		"named", named,
	)
	return must(pyjson.Dumps(obj, pyjson.Options{Indent: pyjson.Spaces(1)}))
}

// TestGoldenReflectTools renders every reflect tool set of prompts/reflect/tools and compares
// the sha256 with testdata/llm/toolschema/reflect_tools.json (tools/goldens/call_with_tools.py).
func TestGoldenReflectTools(t *testing.T) {
	want := must(pyjson.Loads(must(os.ReadFile("../../../testdata/llm/toolschema/reflect_tools.json")))).(*pyjson.OrderedMap)
	files := must(filepath.Glob("../../../prompts/reflect/tools/*.json"))
	if len(files) != want.Len() || len(files) == 0 {
		t.Fatalf("%d tool sets, %d goldens", len(files), want.Len())
	}
	for _, f := range files {
		raw := must(pyjson.Loads(must(os.ReadFile(f)))).([]any)
		tools := make([]Tool, len(raw))
		for i, r := range raw {
			tools[i] = r.(*pyjson.OrderedMap)
		}
		sum := sha256.Sum256([]byte(toolTurns(tools)))
		if w, _ := want.Get(filepath.Base(f)); hex.EncodeToString(sum[:]) != w {
			t.Errorf("%s: rendering differs from the golden", filepath.Base(f))
		}
	}
}
