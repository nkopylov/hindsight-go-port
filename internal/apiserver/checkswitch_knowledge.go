package apiserver

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/embed"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/media"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

// ingests reports whether this server runs knowledge_ingest tasks.
func ingests(cfg *config.Config, environ []string) bool {
	return cfg.Static.EnableKB && embed.Check(&cfg.Static, environ) == nil
}

// runnable are the operation types this server runs with these settings.
func runnable(cfg *config.Config, environ []string) []string {
	types := worker.PortedOnly().OperationTypes
	if !ingests(cfg, environ) {
		types = slices.DeleteFunc(types, func(t string) bool { return t == "knowledge_ingest" })
	}
	return types
}

func (r *switchReport) knowledge(ctx context.Context, tx pgx.Tx, schemaName string, table func(string) string, cfg *config.Config, environ []string) error {
	var kbs, docs, passages, avs, waiting int64
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM `+table("banks")+` WHERE kind = 'knowledge'), count(*),
		(SELECT count(*) FROM `+table("kb_passages")+`), count(*) FILTER (WHERE media_type IN ('audio', 'video')),
		count(*) FILTER (WHERE media_type IN ('audio', 'video') AND status IN ('pending', 'processing'))
		FROM `+table("kb_documents")).Scan(&kbs, &docs, &passages, &avs, &waiting); err != nil {
		return err
	}
	if kbs == 0 {
		r.ok("no knowledge banks")
		return nil
	}
	var refused schema.RefError
	if err := schema.CheckKnowledgeBackends(ctx, tx, schemaName); errors.As(err, &refused) {
		r.stops("%v", err)
	} else if err != nil {
		return err
	}
	s := &cfg.Static
	if !s.EnableKB {
		r.note("knowledge banks (%d, with %d documents) stay in the database, and nothing reads them: HINDSIGHT_API_ENABLE_KB=false", kbs, docs)
		return nil
	}
	if err := embed.Check(s, environ); err != nil {
		r.loses("knowledge banks (%d, with %d documents) cannot be searched or filled: %v", kbs, docs, err)
	} else if err := r.knowledgeVectors(ctx, tx, schemaName, cfg, environ, kbs, docs, passages); err != nil {
		return err
	}
	if avs > 0 && !media.HasFFmpeg() {
		r.loses("audio and video in knowledge banks (%d documents): what is stored stays searchable, but new files are refused until ffmpeg and ffprobe are on the PATH", avs)
	}
	if waiting > 0 && !media.HasFFmpeg() {
		r.stops("audio or video files wait to be ingested (%d), which fails here without ffmpeg and ffprobe on the PATH. Install ffmpeg, or let Hindsight finish them", waiting)
	}
	return nil
}

// knowledgeVectors compares the size of the stored vectors with the embedder's: Hindsight does not store which model
// made them.
func (r *switchReport) knowledgeVectors(ctx context.Context, tx pgx.Tx, schemaName string, cfg *config.Config, environ []string, kbs, docs, passages int64) error {
	if passages == 0 {
		r.ok("knowledge banks (%d, with %d documents) hold no vectors yet", kbs, docs)
		return nil
	}
	var stored int
	if err := tx.QueryRow(ctx, `SELECT a.atttypmod FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = 'kb_passages' AND a.attname = 'embedding'`, schemaName).Scan(&stored); err != nil {
		return err
	}
	provider, model, dim := knowledgeModel(&cfg.Static, environ)
	const again = "Vectors of another model cannot be used: with a new model, delete the knowledge banks and ingest their documents again"
	switch {
	case dim == 0:
		r.note("knowledge banks (%d, with %d documents) have vectors of %d dimensions; check that %s %s is the model that made them. %s",
			kbs, docs, stored, provider, model, again)
	case dim != stored:
		r.loses("knowledge banks (%d, with %d documents) cannot be searched or filled: their vectors have %d dimensions, and %s %s makes %d. "+
			"Set HINDSIGHT_API_KB_EMBEDDINGS_* to the model that made them. %s", kbs, docs, stored, provider, model, dim, again)
	default:
		r.ok("the vectors of your knowledge banks (%d, with %d documents) and %s %s have %d dimensions", kbs, docs, provider, model, dim)
	}
	return nil
}

// knowledgeModel is the embedder of knowledge banks with its dimension; 0 when only the model itself can tell.
func knowledgeModel(s *config.StaticConfig, environ []string) (provider, model string, dim int) {
	if s.KBEmbeddingsProvider == "text" {
		if side, err := config.EmbeddingsSide(environ, config.KBTextSide); side == nil && err == nil {
			return embeddingModel(s)
		}
		return "text", "(HINDSIGHT_API_KB_TEXT_EMBEDDINGS_*)", 0
	}
	e, err := embed.New(s, environ, nil)
	if err != nil {
		return s.KBEmbeddingsProvider, "", 0
	}
	if s.KBEmbeddingsDimensions != nil {
		dim = *s.KBEmbeddingsDimensions
	}
	return e.Provider(), e.Model(), dim
}
