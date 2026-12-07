package scenario

import (
	"fmt"
	"os"
	"regexp"

	"gopkg.in/yaml.v3"
)

// RecallSet is a recall query set: corpus/queries/*.yaml (each query names its scenario and bank) or
// corpus/private/queries.yaml (one bank_id and defaults for every query).
type RecallSet struct {
	BankID   string           `yaml:"bank_id"`
	Defaults map[string]any   `yaml:"defaults"`
	Queries  []map[string]any `yaml:"queries"`
}

// queryBodyKeys are the recall request fields a query or the file defaults may set, in body order.
var queryBodyKeys = []string{"query", "types", "query_timestamp", "budget", "max_tokens"}

var unsafeNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// LoadRecallSet reads a query set.
func LoadRecallSet(path string) (*RecallSet, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var qf RecallSet
	if err := yaml.Unmarshal(b, &qf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &qf, nil
}

// Steps returns one recall http step per query of the scenario: a query with a "scenario" key belongs
// to that scenario, one without belongs to every scenario. Steps are numbered from first.
func (qf *RecallSet) Steps(scenario string, first int) ([]*Step, error) {
	var steps []*Step
	for i, q := range qf.Queries {
		if s, ok := q["scenario"]; ok && s != scenario {
			continue
		}
		id, _ := q["id"].(string)
		bank, _ := q["bank"].(string)
		if bank == "" {
			bank = qf.BankID
		}
		if id == "" || bank == "" {
			return nil, fmt.Errorf("query %d: id and bank (or the file's bank_id) are required", i+1)
		}
		body := &yaml.Node{Kind: yaml.MappingNode}
		for _, k := range queryBodyKeys {
			v, ok := q[k]
			if !ok {
				v, ok = qf.Defaults[k]
			}
			if !ok || v == nil {
				continue
			}
			var vn yaml.Node
			if err := vn.Encode(v); err != nil {
				return nil, fmt.Errorf("query %s: %s: %w", id, k, err)
			}
			body.Content = append(body.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, &vn)
		}
		steps = append(steps, &Step{
			Name: fmt.Sprintf("%02d-q-%s", first+len(steps), unsafeNameRe.ReplaceAllString(id, "_")),
			Kind: KindHTTP,
			HTTP: &HTTPStep{Method: "POST", Path: "/v1/default/banks/" + bank + "/memories/recall", Body: body},
		})
	}
	return steps, nil
}
