-- The keys of a record: the flights, the tickets and the locators of other
-- systems that it holds, as short strings in 1 column. The lookups of the
-- store read this column (pkg/store/keys.go has the form of each key).
--
-- Before, a lookup asked for the records whose whole state contains a
-- part, and a GIN index held each path of each state. That index was the
-- largest part of the write of a record: a load of 20,000 records took 2.5
-- seconds for it and 0.5 seconds for the rows. The index of the keys takes
-- 0.4 seconds for the same load. Each figure has the work that the index
-- puts off in its pending list. A load of 100,000 records through the
-- store took 35 seconds, and takes 25.
--
-- This migration adds the column, the function that makes the keys, 2
-- triggers and the index of the keys, and it drops the index of the whole
-- state. The function is the same as recordKeys in Go. The store sends the
-- keys with each row that it inserts. A trigger fills the keys of a row
-- that comes with none, and a second trigger makes the keys again when the
-- state of a row changes, so that each writer has them right: a process of
-- an older version too, while it still runs.
--
-- The trigger of an INSERT runs after the row is in, and only for a row
-- with no keys. A trigger that runs before each row stops COPY from
-- writing its rows many at a time.
--
-- The records that are there have no keys after this migration. The store
-- fills them before migration 0011, 1 partition at a time (fillPNRKeys in
-- pkg/store/migrate.go), and it answers no lookup before that. The index
-- of the keys is made here, with nothing in it: the fill then puts each
-- record in it, which is less work than 1 build after the fill, and no
-- build stops the writers of a full table. The index of the state goes
-- first, because the fill writes each row again, and with that index
-- there the fill took 2 times as long.
--
-- Nothing in jetway reads pnr_state_idx after this. A user who has queries
-- of their own on the state makes it again with:
--
--   CREATE INDEX pnr_state_idx ON pnr USING gin (state jsonb_path_ops);
--
-- A row trigger on a partitioned table needs PostgreSQL 13.
--
-- The column has the collation "C": its index compares the bytes of 2
-- keys. With the collation of the database, en_US.UTF-8 in the measure,
-- the index compared each pair of keys by the rules of a language, and the
-- index of the keys cost more at a load than the index of the state: 2.9
-- seconds for 20,000 records against 2.5, and the load of 100,000 records
-- through the store was not faster. With "C" it costs 0.4 seconds. A key
-- is matched whole and byte for byte, so the order of the keys means
-- nothing to a lookup.
ALTER TABLE pnr ADD COLUMN IF NOT EXISTS keys text[] COLLATE "C";

-- The function is in PL/pgSQL and not in SQL. A function in SQL is planned
-- again in each statement that calls it, and its plan took 0.9 ms: the
-- write of 1 record went from 1.7 ms to 2.6 ms. PL/pgSQL keeps its plans
-- for the session, and 1 call takes 30 microseconds.
CREATE OR REPLACE FUNCTION jetway_pnr_keys(state jsonb) RETURNS text[]
LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE AS $$
DECLARE
    keys text[] := '{}';
    e jsonb;
    c text;
    f text;
    d text;
    n text;
    a text;
    b text;
BEGIN
    IF jsonb_typeof(state->'segments') = 'array' THEN
        FOR e IN SELECT * FROM jsonb_array_elements(state->'segments') LOOP
            c := coalesce(e->>'carrier', '');
            f := coalesce(e->>'flight_num', '');
            d := upper(coalesce(e->>'wire_date', '') COLLATE "C");
            IF c <> '' AND f <> '' THEN
                n := ltrim(f, '0');
                IF n = '' THEN
                    n := '0';
                END IF;
                IF d <> '' THEN
                    keys := keys || ('F|' || c || '|' || n || '|' || d);
                END IF;
                keys := keys || ('N|' || c || '|' || n);
            END IF;
            IF c <> '' AND d <> '' THEN
                keys := keys || ('D|' || c || '|' || d);
            END IF;
        END LOOP;
    END IF;
    IF jsonb_typeof(state->'tickets') = 'array' THEN
        FOR e IN SELECT * FROM jsonb_array_elements(state->'tickets') LOOP
            a := coalesce(e->'number'->>'airline_code', '');
            b := coalesce(e->'number'->>'serial', '');
            IF a <> '' OR b <> '' THEN
                keys := keys || ('T|' || a || '|' || b);
            END IF;
        END LOOP;
    END IF;
    IF jsonb_typeof(state->'locators') = 'array' THEN
        FOR e IN SELECT * FROM jsonb_array_elements(state->'locators') LOOP
            a := coalesce(e->>'owner', '');
            b := coalesce(e->>'value', '');
            IF b <> '' THEN
                keys := keys || ('L|' || b);
                IF a <> '' THEN
                    keys := keys || ('O|' || a || '|' || b);
                END IF;
            END IF;
        END LOOP;
    END IF;
    RETURN keys;
END $$;

CREATE OR REPLACE FUNCTION jetway_pnr_set_keys() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.keys := jetway_pnr_keys(NEW.state);
    RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION jetway_pnr_fill_keys() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE pnr SET keys = jetway_pnr_keys(NEW.state)
    WHERE id = NEW.id AND purge_at = NEW.purge_at AND keys IS NULL;
    RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS pnr_keys_insert ON pnr;
CREATE TRIGGER pnr_keys_insert AFTER INSERT ON pnr
    FOR EACH ROW WHEN (NEW.keys IS NULL) EXECUTE FUNCTION jetway_pnr_fill_keys();

DROP TRIGGER IF EXISTS pnr_keys_update ON pnr;
CREATE TRIGGER pnr_keys_update BEFORE UPDATE OF state ON pnr
    FOR EACH ROW EXECUTE FUNCTION jetway_pnr_set_keys();

DROP INDEX IF EXISTS pnr_state_idx;
CREATE INDEX IF NOT EXISTS pnr_keys_idx ON pnr USING gin (keys);
