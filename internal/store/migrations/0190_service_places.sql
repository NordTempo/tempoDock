-- The names a service had before. A release from before a rename is not
-- run with the addresses it had then, a service's activity includes what
-- it did under an earlier name, and whoever asks for that name is told
-- the new one.
CREATE TABLE service_places (
    id             INTEGER PRIMARY KEY,
    service_id     INTEGER NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    environment_id INTEGER REFERENCES environments (id) ON DELETE SET NULL,
    name           TEXT NOT NULL,
    -- next_release is the first release number after it left the name.
    next_release   INTEGER NOT NULL,
    since          TIMESTAMP NOT NULL,
    left_at        TIMESTAMP NOT NULL
);
CREATE INDEX service_places_service ON service_places (service_id);
CREATE INDEX service_places_environment ON service_places (environment_id, name);
