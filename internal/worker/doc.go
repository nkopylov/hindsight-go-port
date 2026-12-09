// Package worker is the in-process worker: it claims async operations, runs them on the engine and
// writes their terminal state.
//
// Left for phase 4:
//   - the task types other than batch_retain and graph_maintenance (NotPortedError): file_convert_retain and the
//     _file_metadata step of batch_retain, import/export/clone, consolidation, vector_index_maintenance,
//     refresh_mental_model, knowledge_ingest, webhook_delivery;
//   - wall-clock ceilings per task type (the outcome of a timeout is classified, nothing raises it yet);
//   - the dropped-operations-table check of the terminal writes;
//   - tenant schemas: one schema is polled, there is no schema rotation;
//   - stage holders, progress and stats logging, pool and database-wait logging, metrics;
//   - a standalone worker process;
//   - the maintenance loop.
package worker
