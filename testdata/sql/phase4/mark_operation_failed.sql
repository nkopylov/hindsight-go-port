-- golden: mark_operation_failed
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._mark_operation_failed
-- statement 1 fetchrow ["00000000-0000-4000-8000-000000000001", "RuntimeError: boom\n\nTraceback:\n(traceback unavailable)"]

                        UPDATE public.async_operations
                        SET status = 'failed', error_message = $2, updated_at = NOW()
                        WHERE operation_id = $1 AND status <> 'cancelled'
                        RETURNING operation_id
                        
-- statement 2 fetchrow ["00000000-0000-4000-8000-000000000001"]

                SELECT result_metadata, bank_id
                FROM public.async_operations
                WHERE operation_id = $1
                
