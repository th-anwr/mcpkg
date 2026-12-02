-- mcpkg:no-transaction
--
-- tools.source_keys holds the top-level keys of tools.sources: the names of
-- the discovery sources that found the tool. The per-source count used to
-- read every sources document from TOAST, about 2 GB with 187k tools, which
-- took 44 s on a cold cache (N40). These keys are a few bytes in the heap.
-- Discovery sets them in the same statement as every write of sources.
--
-- The backfill reads every sources document once, so this file runs outside
-- a transaction (first line) and commits as it goes. The column is added and
-- committed first, so the exclusive lock on tools lasts only for that catalog
-- change. Then each range of 1000 ids is filled and committed on its own, so
-- no transaction holds row locks for long. The loop re-reads max(id), so it
-- also covers tools created while it runs. If the run stops part way, the
-- next migrate runs the whole file again, which is safe.
DO $$
DECLARE
  batch_size CONSTANT bigint := 1000;
  lo bigint;
BEGIN
  ALTER TABLE tools ADD COLUMN IF NOT EXISTS source_keys TEXT[] NOT NULL DEFAULT '{}';
  COMMIT;
  SELECT min(id) INTO lo FROM tools;
  WHILE lo <= (SELECT max(id) FROM tools) LOOP
    UPDATE tools SET source_keys = ARRAY(SELECT jsonb_object_keys(sources))
      WHERE id >= lo AND id < lo + batch_size;
    COMMIT;
    lo := lo + batch_size;
  END LOOP;
END
$$;
