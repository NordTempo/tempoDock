-- The databases inside a shared database's server, one per name.
CREATE TABLE shared_databases (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    service_id INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (service_id, name)
);

-- An environment's login to one of them. Its services reference the
-- connection by name as they would a database service: ${{main.DATABASE_URL}}.
CREATE TABLE database_connections (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    database_id      INTEGER NOT NULL REFERENCES shared_databases (id) ON DELETE CASCADE,
    environment_id   INTEGER NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    -- What the server is called in the environment's network: the name of
    -- the environment's first connection to it.
    host             TEXT NOT NULL,
    access           TEXT NOT NULL CHECK (access IN ('owner', 'write', 'read')),
    login            TEXT NOT NULL,
    password         BLOB NOT NULL,
    connection_limit INTEGER NOT NULL,
    created_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_by       TEXT NOT NULL,
    UNIQUE (environment_id, name),
    UNIQUE (database_id, environment_id)
);
