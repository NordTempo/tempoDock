-- A project's data on its way into a shared database, or out of it. Once
-- the services switch, one of the two is read only until the move ends, and
-- a release after switched_after may have written to the new one.
CREATE TABLE database_moves (
    connection_id INTEGER PRIMARY KEY REFERENCES database_connections (id) ON DELETE CASCADE,
    service_id    INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    moves_out     BOOLEAN NOT NULL,
    switched_after INTEGER
);
CREATE INDEX database_moves_service ON database_moves (service_id);
