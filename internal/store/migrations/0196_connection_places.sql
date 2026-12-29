-- The names shared databases had in an environment before they were
-- disconnected from it. A release from then isn't run once a service has
-- that name.
CREATE TABLE connection_places (
    id             INTEGER PRIMARY KEY,
    environment_id INTEGER NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    name           TEXT NOT NULL,
    since          TIMESTAMP NOT NULL,
    left_at        TIMESTAMP NOT NULL
);
CREATE INDEX connection_places_environment ON connection_places (environment_id);
