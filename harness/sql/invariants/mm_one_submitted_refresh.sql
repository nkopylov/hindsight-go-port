-- source: 12 §6.1, F-P5-9; plan P5.22
-- A submit folds into any pending refresh of the model under the bank row lock, so two rows that are still as
-- submitted cannot exist. More than one pending row can: POST /operations/{id}/retry and the retry backoff put a
-- row back to pending beside a newer submit (FC5-1); both leave updated_at after created_at.
SELECT bank_id, task_payload ->> 'mental_model_id' AS mental_model_id, count(*) AS pending
FROM async_operations
WHERE operation_type = 'refresh_mental_model' AND status = 'pending'
  AND updated_at = created_at AND next_retry_at IS NULL
GROUP BY 1, 2
HAVING count(*) > 1
ORDER BY 1, 2
