-- Storage connection kinds (ADR 2026-12-15-sftp-webdav-backups): an SFTP
-- server (endpoint host:port) or a WebDAV folder (endpoint its URL) for
-- backups, beside S3 buckets. host_key pins an SFTP server's key.
ALTER TABLE storage_connections ADD COLUMN kind TEXT NOT NULL DEFAULT 's3'
    CHECK (kind IN ('s3', 'sftp', 'webdav'));
ALTER TABLE storage_connections ADD COLUMN username TEXT NOT NULL DEFAULT '';
ALTER TABLE storage_connections ADD COLUMN host_key TEXT NOT NULL DEFAULT '';
