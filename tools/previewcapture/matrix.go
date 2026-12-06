package main

import "encoding/json"

type bankSpec struct {
	bank     string
	setup    []Step
	previews []preview
}

type preview struct {
	name string
	body string
}

func put(body string) Step { return Step{Method: "PUT", Path: "", JSON: json.RawMessage(body)} }

func config(updates string) Step {
	return Step{Method: "PATCH", Path: "/config", JSON: json.RawMessage(`{"updates":` + updates + `}`)}
}

func directive(body string) Step {
	return Step{Method: "POST", Path: "/directives", JSON: json.RawMessage(body)}
}

var (
	retain        = preview{"retain", `{"operation":"retain"}`}
	consolidation = preview{"consolidation", `{"operation":"consolidation"}`}
	reflect       = preview{"reflect", `{"operation":"reflect"}`}
)

func strategy(name string) preview {
	label := name
	if label == "" {
		label = "empty"
	}
	return preview{"retain-strategy-" + label, `{"operation":"retain","strategy":` + string(mustJSON(name)) + `}`}
}

const labels = `[{"key":"topic","description":"What the text is about","type":"multi-values","values":[{"value":"work","description":"jobs and projects"},{"value":"family"},{"value":"travel"}]},` +
	`{"key":"mood","type":"value","optional":false,"values":[{"value":"positive"},{"value":"negative"}]},{"key":"place","type":"text","tag":true}]`

const strategies = `{"deep":{"retain_extraction_mode":"verbose","retain_mission":"Keep every technical decision."},` +
	`"raw":{"retain_extraction_mode":"chunks","retain_chunk_size":1200},"labels":{"entity_labels":` + labels + `,"entities_allow_free_form":false},` +
	`"sized":{"retain_chunk_size":2000,"retain_structured_chunk_size":900},"inert":{"llm_provider":"none"}}`

// banks is the matrix: each bank is set up once, then previewed per entry. Case names are
// <bank without the pv- prefix>-<preview>.
var banks = []bankSpec{
	{"pv-default", []Step{put(`{}`)}, []preview{retain, consolidation, reflect, strategy("nope"), strategy("")}},
	{"pv-verbose", []Step{put(`{}`), config(`{"retain_extraction_mode":"verbose"}`)}, []preview{retain}},
	{"pv-verbatim", []Step{put(`{}`), config(`{"retain_extraction_mode":"verbatim"}`)}, []preview{retain}},
	{"pv-concise", []Step{put(`{}`), config(`{"retain_extraction_mode":"concise"}`)}, []preview{retain}},
	{"pv-custom", []Step{put(`{}`), config(`{"retain_extraction_mode":"custom","retain_custom_instructions":"Extract only decisions.\nIgnore greetings."}`)}, []preview{retain}},
	{"pv-custom-empty", []Step{put(`{}`), config(`{"retain_extraction_mode":"custom"}`)}, []preview{retain}},
	{"pv-custom-mission", []Step{put(`{}`), config(`{"retain_extraction_mode":"custom","retain_custom_instructions":"List people only.","retain_mission":"Who is involved."}`)}, []preview{retain}},
	{"pv-chunks", []Step{put(`{}`), config(`{"retain_extraction_mode":"chunks"}`)}, []preview{retain, consolidation}},
	{"pv-mission", []Step{put(`{}`), config(`{"retain_mission":"Track the user's travel plans and dates."}`)}, []preview{retain, reflect}},
	{"pv-mission-blank", []Step{put(`{}`), config(`{"retain_mission":"   "}`)}, []preview{retain}},
	{"pv-verbose-mission", []Step{put(`{}`), config(`{"retain_extraction_mode":"verbose","retain_mission":"Only health facts."}`)}, []preview{retain}},
	{"pv-labels", []Step{put(`{}`), config(`{"entity_labels":` + labels + `}`)}, []preview{retain}},
	{"pv-labels-strict", []Step{put(`{}`), config(`{"entity_labels":` + labels + `,"entities_allow_free_form":false}`)}, []preview{retain}},
	{"pv-labels-object", []Step{put(`{}`), config(`{"entity_labels":{"attributes":[{"key":"priority","type":"value","values":[{"value":"high"},{"value":"low"}]}]}}`)}, []preview{retain}},
	{"pv-labels-verbatim-mission", []Step{put(`{}`), config(`{"entity_labels":` + labels + `,"retain_extraction_mode":"verbatim","retain_mission":"Label everything."}`)}, []preview{retain}},
	{"pv-free-form-off", []Step{put(`{}`), config(`{"entities_allow_free_form":false}`)}, []preview{retain}},
	{"pv-chunk-sizes", []Step{put(`{}`), config(`{"retain_chunk_size":1500,"retain_structured_chunk_size":800}`)}, []preview{retain}},
	{"pv-obs-mission", []Step{put(`{}`), config(`{"observations_mission":"Observations are stable preferences of the user."}`)}, []preview{consolidation}},
	{"pv-tz", []Step{put(`{}`), config(`{"default_timezone":"Europe/Berlin"}`)}, []preview{consolidation, reflect}},
	{"pv-obs-mission-tz", []Step{put(`{}`), config(`{"observations_mission":"Track habits.","default_timezone":"America/New_York"}`)}, []preview{consolidation}},
	{"pv-reflect-mission", []Step{put(`{}`), config(`{"reflect_mission":"You are a careful family assistant."}`)}, []preview{reflect}},
	{"pv-reflect-mission-tz", []Step{put(`{}`), config(`{"reflect_mission":"Answer briefly.","default_timezone":"Asia/Tokyo"}`)}, []preview{reflect}},
	{"pv-disposition", []Step{put(`{}`), config(`{"disposition_skepticism":5,"disposition_literalism":1,"disposition_empathy":4}`)}, []preview{reflect}},
	{"pv-name", []Step{put(`{"name":"Ada Lovelace","mission":"Legacy mission from the profile."}`)}, []preview{reflect}},
	{"pv-name-overridden", []Step{put(`{"name":"Grace","mission":"Legacy mission."}`), config(`{"reflect_mission":"Config mission wins."}`)}, []preview{reflect}},
	{"pv-directives", []Step{put(`{}`),
		directive(`{"name":"Formal","content":"Always answer formally.","priority":5}`),
		directive(`{"name":"Units","content":"Use metric units.","priority":10}`),
		directive(`{"name":"Off","content":"This one is inactive.","is_active":false}`),
		directive(`{"name":"Tagged","content":"Only for tagged reflects.","tags":["work"]}`)}, []preview{reflect}},
	{"pv-directives-inactive", []Step{put(`{}`), directive(`{"name":"Off","content":"Inactive only.","is_active":false}`)}, []preview{reflect}},
	{"pv-decision", []Step{put(`{}`), config(`{"reflect_use_decision_model":true}`)}, []preview{reflect}},
	{"pv-strategies", []Step{put(`{}`), config(`{"retain_strategies":` + strategies + `}`)},
		[]preview{retain, strategy("deep"), strategy("raw"), strategy("labels"), strategy("sized"), strategy("inert"), strategy("nope"), strategy(""), consolidation}},
	{"pv-default-strategy", []Step{put(`{}`), config(`{"retain_strategies":` + strategies + `,"retain_default_strategy":"deep"}`)},
		[]preview{retain, strategy("raw"), strategy(""), reflect}},
	{"pv-default-strategy-ghost", []Step{put(`{}`), config(`{"retain_strategies":` + strategies + `,"retain_default_strategy":"ghost"}`)}, []preview{retain}},
	{"pv-unicode", []Step{put(`{"name":"Мария 🧭"}`), config(`{"retain_mission":"Запоминай поездки — «важно» & <b>точно</b>\n2-я строка","reflect_mission":"Antworte auf Deutsch, bitte. 🙂"}`)}, []preview{retain, reflect}},
	{"pv-all", []Step{put(`{"name":"Everything"}`),
		config(`{"retain_extraction_mode":"verbose","retain_mission":"All facts.","entity_labels":` + labels + `,"entities_allow_free_form":false,` +
			`"observations_mission":"Stable facts.","default_timezone":"Europe/Moscow","reflect_mission":"Be thorough.",` +
			`"disposition_skepticism":2,"disposition_literalism":4,"disposition_empathy":5,"retain_chunk_size":2500}`),
		directive(`{"name":"Cite","content":"Cite the memories you used.","priority":1}`)}, []preview{retain, consolidation, reflect}},
	{"pv-deleted", []Step{put(`{}`), {Method: "DELETE", Path: ""}}, []preview{retain, reflect}},
	{"pv-missing", nil, []preview{retain, consolidation}},
	{"pv-errors", []Step{put(`{}`)}, []preview{{"bad-operation", `{"operation":"recall"}`}, {"bad-strategy", `{"strategy":7}`}, {"default", `{}`}}},
}

// matrix expands banks into cases in file order.
func matrix() []Case {
	var out []Case
	for _, b := range banks {
		for _, p := range b.previews {
			out = append(out, Case{Name: b.bank[len("pv-"):] + "-" + p.name, Bank: b.bank, Setup: b.setup, Request: json.RawMessage(p.body)})
		}
	}
	return out
}
