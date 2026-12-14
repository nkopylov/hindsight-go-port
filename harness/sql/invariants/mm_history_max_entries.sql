-- source: 12 §2.8 (mental_model_history_max_entries, default 50, versions and failures capped apart); plan P5.22
SELECT bank_id, mental_model_id, coalesce(content ->> 'kind', '') = 'refresh_failed' AS failures, count(*) AS entries
FROM mental_model_history
GROUP BY 1, 2, 3
HAVING count(*) > 50
ORDER BY 1, 2, 3
