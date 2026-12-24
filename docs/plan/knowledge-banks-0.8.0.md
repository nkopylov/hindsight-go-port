# v0.8.0: knowledge banks, and Hindsight 1.4.1

A knowledge bank keeps documents word for word and finds the right passage in them; no model rewrites anything. It is the
last large feature of Hindsight that is switched on by default and missing here. Hindsight 1.4.1, released on
2026-12-22, comes first: its fixes touch the same code.

## What is added

| Part | What |
|---|---|
| Hindsight 1.4.1 | labels with any key, a long text without `document_id`, the session sweep, the setting `KB_EMBED_EXCLUDE_TAGS`, `has_original` |
| Banks and documents | the routes below `/v1/default/knowledge-banks`, the task `knowledge_ingest`, per-bank settings |
| Files | text, Office and web files, PDF pages as picture and text, images |
| Search | by meaning, by keyword and by document; the reranker; tags; the trace |
| Embedders | `text` (the memory banks' own), `openai`, `gemini`, `vertex`, `voyage`, `cohere` |
| Around it | the MCP tools and `/mcp/kb/{bank_id}/`, linked knowledge banks in reflect, metrics, `check-switch` |

## What is not

- **`local`, Hindsight's default embedder.** EmbeddingGemma 2 is a 3.7 GB model that runs in Python. The server starts
  with the default setting; using a knowledge bank then answers with an error that names the setting to change. Vectors
  of different models cannot be mixed, so the port never picks another embedder by itself.
- **Audio and video.** They need FFmpeg inside the server. Such a file is refused, as in Hindsight's slim image.
- **Ingestion strategies and stores written in Python.**

## Order

1. The shared types, `internal/knowledge/kb`.
2. Side by side, each on its own branch: Hindsight 1.4.1; the store and its search; the splitters; the embedders and
   the reranker; the service with its routes and its task.
3. MCP, reflect, the refusals between the two kinds of bank, metrics and `check-switch`.
4. The whole: system tests of 1.4.1, a side-by-side comparison, speed and memory, documents.

## When it is done

- With the same embedder behind both servers, the same files give the same passages, rows and search order. PDF text
  and page pictures may differ; how much is measured.
- A bank filled by one server is searched and extended by the other, and a task queued by one is run by the other.
- The system tests for knowledge banks pass, and the 490 of v0.7.0 still do.
- A server that does not use knowledge banks starts as fast and needs as much memory as v0.7.0.

## Risks

- **Search order** comes from floating point sums over several candidate lists. It is compared with a fixed embedder.
- **Rendering.** Both servers use PDFium, but not the same build, and the picture is scaled by different code.
- **Hostile files.** Limits on pages, pixels, memory and time hold here too.
