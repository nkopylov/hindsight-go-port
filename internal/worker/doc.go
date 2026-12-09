// Package worker is the in-process worker: it claims async operations, runs them on the engine and
// writes their terminal state.
//
// Left for phase 4:
//   - the task types other than batch_retain and graph_maintenance (NotPortedError): file_convert_retain and the
//     _file_metadata step of batch_retain, import/export/clone, consolidation (its webhooks,
//     backoff and dedup on retry), vector_index_maintenance,
//     refresh_mental_model, knowledge_ingest, webhook_delivery;
//   - the retry scenarios: the defer counters and backoff for append conflicts, upstream rate
//     limits and store backpressure, the embedding-model-mismatch deferral;
//   - wall-clock ceilings per task type and the timeout notification;
//   - the dropped-operations-table check of the terminal writes;
//   - tenant schemas: one schema is polled, there is no schema rotation;
//   - stage holders, progress and stats logging, pool and database-wait logging, metrics;
//   - a standalone worker process;
//   - the maintenance loop.
package worker
