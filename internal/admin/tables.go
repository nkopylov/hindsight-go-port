// Package admin is hindsight-admin's database work: backup and restore of a schema as binary
// COPY streams in a zip with a JSON manifest, and release of tasks held by workers.
package admin

// BackupTables are the backed-up tables in foreign-key order: restore copies them in this order
// and truncates them in reverse.
var BackupTables = []string{
	"banks",
	"bank_aliases",
	"attachments",
	"documents",
	"entities",
	"chunks",
	"memory_units",
	"invalidated_memory_units",
	"unit_entities",
	"entity_cooccurrences",
	"memory_links",
	"observation_history",
	"mental_models",
	"mental_model_history",
	"knowledge_pages",
	"directives",
	"async_operations",
	"webhooks",
	"file_storage",
	"kb_documents",
	"kb_passages",
	"kb_passage_vectors",
	"kb_staged_passages",
	"kb_staged_passage_vectors",
	"audit_log",
	"llm_requests",
	"graph_maintenance_queue",
	"entity_maintenance_queue",
	"sessions",
	"session_turns",
	"session_moments",
}

// ManifestVersion is the only manifest version restore accepts.
const ManifestVersion = "2"

func quoteIdent(s string) string {
	b := []byte{'"'}
	for i := range len(s) {
		if s[i] == '"' {
			b = append(b, '"')
		}
		b = append(b, s[i])
	}
	return string(append(b, '"'))
}

// storeTable is "schema".table, or the bare table for an empty schema.
func storeTable(schema, table string) string {
	if schema != "" {
		return `"` + schema + `".` + table
	}
	return table
}
