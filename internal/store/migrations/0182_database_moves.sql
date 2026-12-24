-- A project's data on its way into a shared database, or out of it. Once
-- switching, one of the two is read only until the move ends.
CREATE TABLE database_moves (
    connection_id INTEGER PRIMARY KEY REFERENCES database_connections (id) ON DELETE CASCADE,
    service_id    INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    moves_out     BOOLEAN NOT NULL,
    switching     BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX database_moves_service ON database_moves (service_id);
