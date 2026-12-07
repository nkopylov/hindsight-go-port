//go:build integration

package banks_test

import (
	"context"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

// TestAliasConfigVsPython runs alias, config and knowledge-bank refusal steps against both servers
// and compares every answer and the database after each step.
func TestAliasConfigVsPython(t *testing.T) {
	p := newPairEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	const B = "/v1/default/banks/"
	step := 0
	knowledgeRow := false
	run := func(name string, entries ...*testEntry) {
		t.Helper()
		step++
		p.advance(t, step)
		es := make([]*httpdiff.Entry, len(entries))
		for i, e := range entries {
			es[i] = entry(name+"-"+e.id, e.method, e.path, e.body)
		}
		p.replay(t, ctx, es...)
		if !knowledgeRow {
			p.check(t, ctx, name)
			return
		}
		// The hand-inserted knowledge bank has no vector indexes: compare the dumps only.
		rep, err := dump.Diff(p.state(t, ctx, p.dbA).dump, p.state(t, ctx, p.dbB).dump, p.dumpCfg)
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Empty() {
			t.Fatalf("%s: dumps differ\n%s", name, rep.String())
		}
	}

	run("create",
		te("a", "PUT", B+"ac-a", `{}`),
		te("b", "PUT", B+"ac-b", `{"name":"B"}`))
	run("aliases",
		te("old", "POST", B+"ac-a/aliases", `{"alias":"ac-old"}`),
		te("new", "POST", B+"ac-a/aliases", `{"alias":"ac-new","primary":true}`),
		te("taken", "POST", B+"ac-b/aliases", `{"alias":"ac-old"}`),
		te("bank-name", "POST", B+"ac-b/aliases", `{"alias":"ac-a"}`),
		te("b-alias", "POST", B+"ac-b/aliases", `{"alias":"ac-b2","primary":true}`))
	run("primary",
		te("promote", "PATCH", B+"ac-old/aliases/ac-old", `{"primary":true}`),
		te("demote", "PATCH", B+"ac-a/aliases/ac-new", `{"primary":false}`),
		te("wrong-bank", "PATCH", B+"ac-b/aliases/ac-old", `{"primary":true}`),
		te("list", "GET", B+"ac-new/aliases", ``),
		te("banks", "GET", "/v1/default/banks", ``))
	run("config",
		te("patch", "PATCH", B+"ac-old/config", `{"updates":{"retain_chunk_size":1800,"HINDSIGHT_API_REFLECT_MISSION":"m","page_default_trigger":{"mode":"delta"}}}`),
		te("patch-new-bank", "PATCH", B+"ac-c/config", `{"updates":{"disposition_empathy":2}}`),
		te("bad", "PATCH", B+"ac-a/config", `{"updates":{"retain_chunk_size":0}}`),
		te("get", "GET", B+"ac-a/config", ``),
		te("profile-overlay", "PATCH", B+"ac-c", `{}`),
		te("reset-b", "DELETE", B+"ac-b2/config", ``),
		te("reset-missing", "DELETE", B+"ac-none/config", ``))
	run("put-via-alias",
		te("put", "PUT", B+"ac-new", `{"name":"via alias","mission":"x"}`),
		te("clear", "DELETE", B+"ac-new/memories", ``))
	run("delete-alias",
		te("delete", "DELETE", B+"ac-a/aliases/ac-new", ``),
		te("delete-again", "DELETE", B+"ac-a/aliases/ac-new", ``),
		te("freed-name", "PUT", B+"ac-new", `{}`))
	p.exec(t, ctx, `
		INSERT INTO public.banks (bank_id, name, disposition, mission, internal_id, kind)
		VALUES ('ac-kb', 'ac-kb', '{"skepticism":3,"literalism":3,"empathy":3}', '', '00000000-0000-0000-0000-00000000abcd', 'knowledge');
		INSERT INTO public.bank_aliases (alias, bank_id) VALUES ('ac-kb-alias', 'ac-kb')`)
	knowledgeRow = true
	var kb []*testEntry
	for _, id := range []string{"ac-kb", "ac-kb-alias"} {
		kb = append(kb,
			te(id+"-config", "GET", B+id+"/config", ``),
			te(id+"-config-patch", "PATCH", B+id+"/config", `{"updates":{}}`),
			te(id+"-config-reset", "DELETE", B+id+"/config", ``),
			te(id+"-put", "PUT", B+id, `{}`),
			te(id+"-patch", "PATCH", B+id, `{"name":"n"}`),
			te(id+"-delete", "DELETE", B+id, ``),
			te(id+"-clear", "DELETE", B+id+"/memories", ``),
			te(id+"-aliases", "GET", B+id+"/aliases", ``),
			te(id+"-alias-create", "POST", B+id+"/aliases", `{"alias":"ac-kb-x"}`),
			te(id+"-alias-create-422", "POST", B+id+"/aliases", `{}`),
			te(id+"-profile", "GET", B+id+"/profile", ``),
			te(id+"-doc-transfer", "GET", B+id+"/document-transfer", ``),
			te(id+"-clone", "POST", B+id+"/clone?target_bank_id=x", ``),
			te(id+"-attachment", "GET", B+id+"/attachments/a1", ``),
			te(id+"-health-llm", "POST", B+id+"/health/llm", ``),
			te(id+"-ignored", "GET", B+id+"/aliases?zzz=1", ``),
			te(id+"-kb-route", "GET", "/v1/default/knowledge-banks/"+id, ``))
	}
	kb = append(kb, te("banks", "GET", "/v1/default/banks", ``))
	run("knowledge", kb...)
	run("cleanup",
		te("a", "DELETE", B+"ac-old", ``),
		te("b", "DELETE", B+"ac-b", ``),
		te("c", "DELETE", B+"ac-c", ``),
		te("new", "DELETE", B+"ac-new", ``),
		te("banks", "GET", "/v1/default/banks", ``))
	p.exec(t, ctx, `DELETE FROM public.bank_aliases WHERE bank_id = 'ac-kb'; DELETE FROM public.banks WHERE bank_id = 'ac-kb'`)
	knowledgeRow = false
	p.check(t, ctx, "after-cleanup")
}

type testEntry struct{ id, method, path, body string }

func te(id, method, path, body string) *testEntry { return &testEntry{id, method, path, body} }
