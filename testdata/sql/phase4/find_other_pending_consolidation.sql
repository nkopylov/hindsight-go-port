-- golden: find_other_pending_consolidation
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._find_other_pending_consolidation
-- statement 1 fetchval ["bank-a", "00000000-0000-4000-8000-000000000001"]

                    SELECT operation_id FROM public.async_operations
                    WHERE bank_id = $1
                      AND operation_type = 'consolidation'
                      AND status = 'pending'
                      AND operation_id != $2
                    LIMIT 1
                    
