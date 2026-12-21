-- Images that deleted and moved environments' releases used on a server
-- (ADR 0035 amendment 3): no release there names them any more, so a
-- prune knows from here that it may remove them. left_at is unix seconds.
CREATE TABLE left_images (
    server_id INTEGER NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    image_id  TEXT NOT NULL,
    left_at   INTEGER NOT NULL,
    PRIMARY KEY (server_id, image_id)
) WITHOUT ROWID;
