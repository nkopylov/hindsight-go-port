-- golden: observation_history_append
-- source: hindsight_api/engine/consolidation/consolidator.py:_append_observation_history
-- statement 1 execute ["00000000-0000-4000-8000-0000000000b1", "bank-a", "{\"previous_text\": null, \"previous_tags\": null, \"previous_occurred_start\": null, \"previous_occurred_end\": null, \"previous_mentioned_at\": null, \"new_source_memory_ids\": null}"]

        INSERT INTO public.observation_history (observation_id, bank_id, content, changed_at)
        VALUES ($1, $2, $3::jsonb, now())
        
-- statement 2 execute ["00000000-0000-4000-8000-0000000000b1", 50]

            DELETE FROM public.observation_history
            WHERE observation_id = $1
              AND id NOT IN (
                  SELECT id FROM public.observation_history
                  WHERE observation_id = $1
                  ORDER BY changed_at DESC, id DESC
                  LIMIT $2
              )
            
