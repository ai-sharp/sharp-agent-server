ALTER TABLE events ADD COLUMN hermes_seq INTEGER CHECK (hermes_seq IS NULL OR hermes_seq >= 0);
-- Backfill only events that carry the matching Hermes run ID and numeric sequence.
UPDATE events SET hermes_seq = json_extract(data, '$.seq')
WHERE seq IN (
    SELECT min(e.seq) FROM events e JOIN runs r ON r.id = e.run_id
    WHERE json_type(e.data, '$.seq') = 'integer'
      AND json_extract(e.data, '$.seq') >= 0
      AND json_extract(e.data, '$.run_id') = r.hermes_run_id
    GROUP BY e.run_id, json_extract(e.data, '$.seq')
);
CREATE UNIQUE INDEX events_hermes_seq ON events(run_id, hermes_seq) WHERE hermes_seq IS NOT NULL;
