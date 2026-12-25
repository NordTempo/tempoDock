-- A domain that works on the server's own network only: its name resolves
-- to a private address.
ALTER TABLE domains ADD COLUMN private BOOLEAN NOT NULL DEFAULT 0;
