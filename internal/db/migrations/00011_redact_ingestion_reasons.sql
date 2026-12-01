-- +goose Up
-- A reason stored before forge errors were redacted can hold the token Forgejo
-- rejected, as "[sha: <token>]". Cut it out. A reason holds one such error.
UPDATE repos
SET ingestion_status_reason =
    substr(ingestion_status_reason, 1, instr(ingestion_status_reason, '[sha: ') + 5)
    || '[redacted]'
    || substr(
        substr(ingestion_status_reason, instr(ingestion_status_reason, '[sha: ')),
        instr(substr(ingestion_status_reason, instr(ingestion_status_reason, '[sha: ')), ']')
    )
WHERE ingestion_status_reason LIKE '%[sha: %]%';

-- +goose Down
-- The removed token isn't restored.
SELECT 1;
