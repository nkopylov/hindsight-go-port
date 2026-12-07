package schemadump

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

const committed = "../../../docs/research/03-schema-public-1.3.0-dim1536.sql"

func TestCommittedDumpRoundTripsAndKeepsOrder(t *testing.T) {
	raw, err := os.ReadFile(committed)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Canonical(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := noiseRe.ReplaceAll(raw, nil); !bytes.Equal(got, want) {
		t.Fatal("canonicalisation of a bankless dump must only strip the noise lines")
	}
	d, _ := Parse(got)
	if n := len(SchemaDDL(d, "public")); n != 5+30+2+29+80+26 {
		t.Errorf("public entries = %d", n)
	}
}

func indexEntry(uid, kind, bank string) string {
	name := "idx_mu_emb_" + kind + "_" + uid
	return "--\n-- Name: " + name + "; Type: INDEX; Schema: public; Owner: -\n--\n\nCREATE INDEX " + name +
		" ON public.memory_units USING hnsw (embedding public.vector_cosine_ops) WHERE ((fact_type = 'x'::text) AND (bank_id = '" +
		bank + "'::text));\n\n\n"
}

func TestPerBankIndexesMapToBankIDs(t *testing.T) {
	const pre = "\\restrict abc\n-- Dumped from database version 18.7\nSET x = 0;\n\n"
	const tail = "--\n-- PostgreSQL database dump complete\n--\n\n\\unrestrict abc\n\n"
	a := pre + indexEntry("ffff000011112222", "worl", "beta") + indexEntry("0000aaaabbbbcccc", "worl", "alpha") + tail
	b := pre + indexEntry("1111000011112222", "worl", "alpha") + indexEntry("eeeeaaaabbbbcccc", "worl", "beta") + tail
	ca, err := Canonical([]byte(a), BankNames{"public": {"ffff000011112222": "beta", "0000aaaabbbbcccc": "alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	cb, err := Canonical([]byte(b), BankNames{"public": {"1111000011112222": "alpha", "eeeeaaaabbbbcccc": "beta"}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ca, cb) {
		t.Fatalf("different uids, same banks: canonical dumps differ\n%s\n---\n%s", ca, cb)
	}
	if s := string(ca); strings.Index(s, "<alpha>") > strings.Index(s, "<beta>") || strings.Contains(s, "restrict") {
		t.Fatalf("unexpected canonical dump:\n%s", s)
	}
	cu, _ := Canonical([]byte(a), nil)
	if !strings.Contains(string(cu), "idx_mu_emb_worl_<BANKUID>") {
		t.Fatal("unknown bank must map to <BANKUID>")
	}
}
