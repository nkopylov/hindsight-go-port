-- golden: record_mental_model_refresh_failure
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._record_mental_model_refresh_failure
-- statement 1 execute ["bank-a", "mm-1"]
UPDATE public.mental_models SET last_refresh_failed_at = now() WHERE bank_id = $1 AND id = $2
-- statement 2 execute ["mm-1", "bank-a", "{\"kind\": \"refresh_failed\", \"outcome\": \"refresh_failed_error\", \"failure_reason\": \"unexpected_error\", \"error_message\": \"_WallTimeoutExceeded: refresh ran past 600s\"}"]

            INSERT INTO public.mental_model_history (mental_model_id, bank_id, content, changed_at)
            VALUES ($1, $2, $3::jsonb, now())
            
-- statement 3 execute ["mm-1", "bank-a", 50]

                DELETE FROM public.mental_model_history
                WHERE mental_model_id = $1 AND bank_id = $2
                  AND content->>'kind' = 'refresh_failed'
                  AND id NOT IN (
                      SELECT id FROM public.mental_model_history
                      WHERE mental_model_id = $1 AND bank_id = $2
                        AND content->>'kind' = 'refresh_failed'
                      ORDER BY changed_at DESC, id DESC
                      LIMIT $3
                  )
                
