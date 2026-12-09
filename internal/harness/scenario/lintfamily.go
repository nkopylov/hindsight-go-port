package scenario

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

const envWorker, envWebhookURL = "HINDSIGHT_API_WORKER_ENABLED", "HINDSIGHT_API_WEBHOOK_URL"

// MinScenarios is the least number of scenarios a corpus directory must hold (plan P2.1).
var MinScenarios = map[string]int{"retain": 40}

// retainCall is one retain request of a step, as lint sees it.
type retainCall struct {
	bank  string
	async bool
	items []map[string]any
}

func stepRetain(st *Step) *retainCall {
	switch st.Kind {
	case KindHTTP:
		h := st.HTTP
		m := retainPathRe.FindStringSubmatch(h.Path)
		if h.Method != "POST" || h.Body == nil || m == nil {
			return nil
		}
		raw, err := nodeJSON(h.Body, nil)
		if err != nil {
			return nil
		}
		var body map[string]any
		if json.Unmarshal(raw, &body) != nil {
			return nil
		}
		rc := &retainCall{bank: m[1]}
		rc.async, _ = body["async"].(bool)
		items, _ := body["items"].([]any)
		for _, it := range items {
			if item, ok := it.(map[string]any); ok {
				rc.items = append(rc.items, item)
			}
		}
		return rc
	case KindHermes:
		if !strings.HasPrefix(st.Hermes.Call, "retain-") {
			return nil
		}
		args, err := st.Hermes.HermesArgs()
		if err != nil {
			return nil
		}
		item := map[string]any{"document_id": args["document_id"], "content": args["content"]}
		if st.Hermes.Call == "retain-turn-append" {
			item["update_mode"] = "append"
		}
		return &retainCall{bank: args["bank"], async: true, items: []map[string]any{item}}
	}
	return nil
}

// appendTarget is the bank/document of an async call whose items all append to one document.
func (rc *retainCall) appendTarget() (string, bool) {
	if rc == nil || !rc.async || len(rc.items) == 0 {
		return "", false
	}
	doc := ""
	for i, it := range rc.items {
		d, _ := it["document_id"].(string)
		if it["update_mode"] != "append" || d == "" || i > 0 && d != doc {
			return "", false
		}
		doc = d
	}
	return rc.bank + "/" + doc, true
}

func workerOff(st *Step) bool {
	return st.Kind == KindRestartServer && strings.EqualFold(st.Restart.Env[envWorker], "false")
}

// lintFold: workers off -> N >= 2 async appends to one document, none waiting for quiescence ->
// wait_quiescent -> restart with the worker on -> wait_quiescent -> dump (plan P2.1).
func lintFold(sc *Scenario) []string {
	const want = "restart_server (worker off), >= 2 async appends to one document with quiesce: false, " +
		"wait_quiescent, restart_server (worker on), wait_quiescent, dump"
	i := slices.IndexFunc(sc.Steps, workerOff)
	if i < 0 {
		return []string{"fold: no restart_server with " + envWorker + "=false; want " + want}
	}
	var out []string
	target, appends := "", 0
	j := i + 1
	for ; j < len(sc.Steps) && sc.Steps[j].Kind != KindWaitQuiescent && sc.Steps[j].Kind != KindRestartServer; j++ {
		st := sc.Steps[j]
		rc := stepRetain(st)
		if rc == nil {
			continue
		}
		t, ok := rc.appendTarget()
		if !ok {
			out = append(out, fmt.Sprintf("fold: step %s retains, but not as an async append to one document", st.Name))
			continue
		}
		switch {
		case target != "" && t != target:
			out = append(out, fmt.Sprintf("fold: step %s appends to %s, earlier appends to %s", st.Name, t, target))
		case st.WantsQuiescence():
			out = append(out, fmt.Sprintf("fold: step %s waits for quiescence; want quiesce: false", st.Name))
		}
		target = t
		appends++
	}
	if appends < 2 {
		out = append(out, fmt.Sprintf("fold: %d appends after the worker-off restart; want %s", appends, want))
	}
	next := func(kind string) bool {
		if j < len(sc.Steps) && sc.Steps[j].Kind == kind {
			j++
			return true
		}
		return false
	}
	if !next(KindWaitQuiescent) {
		return append(out, "fold: no wait_quiescent right after the appends; want "+want)
	}
	for j < len(sc.Steps) && sc.Steps[j].Kind == KindHTTP && sc.Steps[j].HTTP.Method == "GET" {
		j++
	}
	if j >= len(sc.Steps) || sc.Steps[j].Kind != KindRestartServer || workerOff(sc.Steps[j]) {
		return append(out, "fold: no restart_server with the worker on after the wait; want "+want)
	}
	j++
	if !next(KindWaitQuiescent) {
		return append(out, "fold: no wait_quiescent right after the worker-on restart; want "+want)
	}
	if !slices.ContainsFunc(sc.Steps[j:], func(st *Step) bool { return st.Kind == KindDump }) {
		out = append(out, "fold: no dump after the worker-on restart; want "+want)
	}
	return out
}

// lintWebhook: outbox rows must stay pending for the dump, so the worker is off for the whole
// scenario and every retain is synchronous (plan P2.1).
func lintWebhook(sc *Scenario) []string {
	var out []string
	if len(sc.Steps) == 0 || sc.Steps[0].Kind != KindRestartServer {
		return []string{"webhook: the first step must be restart_server with " + envWorker + "=false and " + envWebhookURL}
	}
	env := sc.Steps[0].Restart.Env
	if env[envWebhookURL] == "" {
		out = append(out, "webhook: the first restart_server sets no "+envWebhookURL)
	}
	if !strings.Contains(env["HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS"], "127.0.0.1") {
		out = append(out, "webhook: the first restart_server must set HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS=127.0.0.1")
	}
	for _, st := range sc.Steps {
		if st.Kind == KindRestartServer && !workerOff(st) {
			out = append(out, fmt.Sprintf("webhook: step %s starts the server with the worker on", st.Name))
		}
		if rc := stepRetain(st); rc != nil && rc.async {
			out = append(out, fmt.Sprintf("webhook: step %s retains with async: true", st.Name))
		}
	}
	return out
}

// lintSync: a sync scenario never queues a retain.
func lintSync(sc *Scenario) []string {
	var out []string
	for _, st := range sc.Steps {
		if rc := stepRetain(st); rc != nil && rc.async {
			out = append(out, fmt.Sprintf("sync: step %s retains with async: true", st.Name))
		}
	}
	return out
}

// lintEntityTies finds entity names in one bank whose lower-cased trigram sets are equal although
// the names differ: the trigram probe orders them by random id (04 §6.2, P2-DV-15). Names are the
// caller-supplied entities and the runs of capitalised words in the content.
func lintEntityTies(sc *Scenario) []string {
	names := map[string]map[string]string{} // bank -> lower name -> first spelling
	for _, st := range sc.Steps {
		rc := stepRetain(st)
		if rc == nil {
			continue
		}
		if names[rc.bank] == nil {
			names[rc.bank] = map[string]string{}
		}
		add := func(n string) {
			if l := strings.ToLower(n); names[rc.bank][l] == "" {
				names[rc.bank][l] = n
			}
		}
		for _, it := range rc.items {
			ents, _ := it["entities"].([]any)
			for _, e := range ents {
				if m, ok := e.(map[string]any); ok {
					if t, ok := m["text"].(string); ok {
						add(t)
					}
				}
			}
			if c, ok := it["content"].(string); ok {
				for _, n := range capitalRuns(c) {
					add(n)
				}
			}
		}
	}
	var out []string
	for _, bank := range slices.Sorted(maps.Keys(names)) {
		bySet := map[string][]string{}
		for _, l := range slices.Sorted(maps.Keys(names[bank])) {
			k := strings.Join(Trigrams(l), "\x00")
			if k != "" {
				bySet[k] = append(bySet[k], names[bank][l])
			}
		}
		for _, k := range slices.Sorted(maps.Keys(bySet)) {
			if g := bySet[k]; len(g) > 1 {
				out = append(out, fmt.Sprintf("entity-tie: bank %s has names with equal trigram sets: %q", bank, g))
			}
		}
	}
	return out
}

// Trigrams is pg_trgm's sorted trigram set of s: lower-cased words of letters and digits, each padded
// with two spaces in front and one behind.
func Trigrams(s string) []string {
	set := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		r := []rune("  " + w + " ")
		for i := 0; i+3 <= len(r); i++ {
			set[string(r[i:i+3])] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// capitalRuns returns the runs of consecutive words that start with an upper-case letter.
func capitalRuns(text string) []string {
	var out, run []string
	flush := func() {
		if len(run) > 0 {
			out = append(out, strings.Join(run, " "))
			run = nil
		}
	}
	notAlnum := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	for _, f := range strings.Fields(text) {
		w := strings.TrimFunc(f, notAlnum)
		first := []rune(w)
		if len(first) == 0 || !unicode.IsUpper(first[0]) || strings.TrimLeftFunc(f, notAlnum) != f {
			flush()
		}
		if len(first) == 0 || !unicode.IsUpper(first[0]) {
			continue
		}
		run = append(run, w)
		if strings.TrimRightFunc(f, notAlnum) != f {
			flush()
		}
	}
	flush()
	return out
}

func lintFamilies(sc *Scenario) []string {
	var out []string
	if sc.HasTag(TagFold) {
		out = append(out, lintFold(sc)...)
	}
	webhookEnv := slices.ContainsFunc(sc.Steps, func(st *Step) bool {
		return st.Kind == KindRestartServer && st.Restart.Env[envWebhookURL] != ""
	})
	switch {
	case sc.HasTag(TagWebhook):
		out = append(out, lintWebhook(sc)...)
	case webhookEnv && !sc.HasTag(TagDelivery):
		out = append(out, "webhook: a restart_server sets "+envWebhookURL+" without the webhook tag")
	}
	if sc.HasTag(TagSync) {
		out = append(out, lintSync(sc)...)
	}
	ties := lintEntityTies(sc)
	switch {
	case sc.HasTag(TagEntityTie) && len(ties) == 0:
		out = append(out, "entity-tie: tagged, but no bank has names with equal trigram sets")
	case !sc.HasTag(TagEntityTie):
		out = append(out, ties...)
	}
	return out
}
