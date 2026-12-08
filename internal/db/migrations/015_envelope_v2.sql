-- ADR-0010: envelope-v2 storage on connection_credentials.
-- Every existing row keeps envelope_version 'v1' and opens through the exact
-- legacy ServerKey path; new v2 rows carry the wrapped DEK and wrap metadata
-- beside the envelope. Additive only: existing columns and names are kept.

ALTER TABLE connection_credentials
  ADD COLUMN envelope_version     TEXT NOT NULL DEFAULT 'v1',
  ADD COLUMN wrapped_dek          BYTEA,
  ADD COLUMN wrap_key_ref         TEXT NOT NULL DEFAULT '',
  ADD COLUMN wrap_version         INT NOT NULL DEFAULT 0,
  ADD COLUMN key_version          INT NOT NULL DEFAULT 0,
  ADD COLUMN credential_revision  INT NOT NULL DEFAULT 1;
