package bedrock

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// models.json comes from tools/goldens/bedrock_models.py.
//
//go:embed models.json
var modelsJSON []byte

// class is what a group of models takes in a Converse request.
type class struct {
	// Stop: stopSequences. Cache: cachePoint blocks. Closed: additionalProperties in a tool schema. Defs: $defs in a tool schema.
	Stop, Cache, Closed, Defs bool
	Efforts                   map[string]effort
}

// effort is the part of a request that depends on the reasoning effort.
type effort struct {
	Error       string
	Temperature bool
	Fields      json.RawMessage
	// Usage asks for the count of thinking tokens.
	Usage bool
	// Native says which schemas go to outputConfig: "always", "closed" ones, "small" closed ones or none.
	Native string
	// Tool is how the answer tool is chosen: "forced", "auto", only "offered", or "asked" for in its description.
	Tool string
}

func (e effort) fields() *pyjson.OrderedMap {
	if len(e.Fields) == 0 {
		return pyjson.NewOrderedMap()
	}
	v, err := pyjson.Loads(e.Fields)
	if err != nil {
		panic(err)
	}
	return v.(*pyjson.OrderedMap)
}

var table = sync.OnceValue(func() (t struct {
	Classes []class
	Models  map[string][2]int
	// Aliases are "latest" names with the models they stand for.
	Aliases map[string]string
}) {
	if err := json.Unmarshal(modelsJSON, &t); err != nil {
		panic(err)
	}
	return t
})

// model is a configured model: the id requests name, the region its name carries, and what it takes.
type model struct {
	id, region string
	// name is the configured name without its bedrock/ and converse/ prefixes.
	name      string
	anthropic bool
	// claude also holds for a name without the vendor.
	claude bool
	nova   bool
	class  class
	// maxTokens is the most output tokens the model writes; 0: unknown.
	maxTokens int
}

var (
	regionName = regexp.MustCompile(`^[a-z]{2,}(-[a-z]+)+-\d+$`)
	// minMaxTokens matches the models that refuse fewer than 16 output tokens.
	minMaxTokens = regexp.MustCompile(`openai\.gpt-\d|xai\.grok-|moonshotai\.kimi-k3`)
	regionPrefix = regexp.MustCompile(`^(global|us|eu|apac|jp|au|ca|us-gov)\.`)
)

func lookup(name string) (model, error) {
	id := strings.TrimPrefix(strings.TrimPrefix(name, "bedrock/"), "converse/")
	m := model{name: id}
	if head, rest, ok := strings.Cut(id, "/"); ok && regionName.MatchString(head) {
		m.region, id = head, rest
	}
	t := table()
	if target, ok := t.Aliases[id]; ok {
		id = target
	}
	m.id = id
	key := id
	if strings.HasPrefix(id, "arn:") {
		if parts := strings.Split(id, ":"); len(parts) > 3 {
			m.region = parts[3]
		}
		key = id[strings.LastIndex(id, "/")+1:]
		if strings.Contains(id, ":application-inference-profile/") {
			key = "arn:"
		}
	} else if strings.Contains(id, "/") {
		return m, fmt.Errorf("Bedrock model '%s' names a route this port does not have; it sends every model to the Converse API", name) //nolint:staticcheck // starts with a product name
	}
	base := regionPrefix.ReplaceAllString(key, "")
	m.anthropic = strings.HasPrefix(base, "anthropic")
	m.claude = m.anthropic || strings.HasPrefix(base, "claude")
	m.nova = strings.HasPrefix(base, "amazon.nova")
	fallback := ""
	if m.anthropic {
		fallback = "anthropic."
	}
	for _, k := range []string{key, base, fallback} {
		if row, ok := t.Models[k]; ok {
			m.class, m.maxTokens = t.Classes[row[0]], row[1]
			break
		}
	}
	return m, nil
}

// effort is what the model takes with a reasoning effort; one the table does not know is an error.
func (m model) effort(name string) (effort, error) {
	e, ok := m.class.Efforts[name]
	if !ok {
		return e, fmt.Errorf("unknown reasoning effort '%s' for Bedrock model %s", name, m.id)
	}
	if e.Error != "" {
		return e, badRequest(strings.ReplaceAll(e.Error, "{model}", m.name))
	}
	return e, nil
}
