-- The keys of the records that were there before migration 0010 are filled.
--
-- The fill is a step of the store and not of this file: the store runs it
-- before this migration, 1 partition in 1 transaction, so that no lock is
-- held over the whole book and a fill that stops goes on at the next start
-- (fillPNRKeys in pkg/store/migrate.go). This version in schema_migration
-- says that the fill is done. A database that is migrated by hand needs
-- the same step before this file, for each partition of pnr:
--
--   UPDATE ONLY <partition> SET keys = jetway_pnr_keys(state) WHERE keys IS NULL;
--
-- This file refuses while a record has no keys. A lookup reads the keys
-- only: a record with none is a record that no lookup finds, and nothing
-- says so. The count reads the table 1 time, after a fill that wrote each
-- of its rows.
DO $$
DECLARE
    n bigint;
BEGIN
    SELECT count(*) INTO n FROM pnr WHERE keys IS NULL;
    IF n > 0 THEN
        RAISE EXCEPTION '% records of pnr have no keys: fill them before this migration (the head of 0011_pnr_keys_filled.sql has the statement)', n;
    END IF;
END $$;

-- The fill wrote each row again. The planner has the statistics of the
-- keys from here.
ANALYZE pnr;
