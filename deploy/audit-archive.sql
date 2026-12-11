-- Run only in the independent archive database using its migration identity.
CREATE TABLE archived_audit_events(
 event_id text PRIMARY KEY,
 body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32),
 body jsonb NOT NULL,
 received_at timestamptz NOT NULL DEFAULT now()
);
CREATE ROLE mcpkg_archive_ingest NOLOGIN;
GRANT SELECT,INSERT ON archived_audit_events TO mcpkg_archive_ingest;
REVOKE UPDATE,DELETE,TRUNCATE ON archived_audit_events FROM mcpkg_archive_ingest;
-- Provision a separate LOGIN inheriting only mcpkg_archive_ingest via secrets
-- infrastructure. Never put a password in this migration or this repository.
