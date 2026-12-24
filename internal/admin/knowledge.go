package admin

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbconn"
	dbschema "github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kbstore"
)

// RepairKnowledgeBanks moves the knowledge banks of schema onto pgvector and the native text search and builds their
// missing vector indexes. The server must be stopped.
func RepairKnowledgeBanks(ctx context.Context, url, schema string, dryRun bool) (*dbschema.KnowledgeConversion, error) {
	conn, err := dbconn.Connect(ctx, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	r, err := dbschema.ConvertKnowledgeBackends(ctx, conn, schema, dryRun)
	if err != nil || dryRun || r.NoTables {
		return r, err
	}
	return r, kbstore.BuildVectorIndexes(ctx, conn, schema)
}
