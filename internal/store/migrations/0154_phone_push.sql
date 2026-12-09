-- foreign_keys: off
-- Push to Dock's phone app (ADR 2026-12-09-phone-push). Alert channels
-- gain the phone kind, which sends an org's alerts to its members'
-- phones; rebuilt to widen the CHECK on kind, and alert_notices and
-- alert_channel_copies reference it by id, which stays.
CREATE TABLE alert_channels_new (
    id               INTEGER PRIMARY KEY,
    org_id           INTEGER REFERENCES orgs (id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    kind             TEXT NOT NULL CHECK (kind IN ('webhook', 'slack', 'discord', 'pushover', 'email', 'phone')),
    target           TEXT NOT NULL,
    config           BLOB NOT NULL,
    min_severity     TEXT NOT NULL CHECK (min_severity IN ('warning', 'critical')),
    renotify_minutes INTEGER NOT NULL DEFAULT 0,
    created_at       DATETIME NOT NULL,
    last_sent_at     DATETIME,
    last_error       TEXT NOT NULL DEFAULT '',
    last_error_at    DATETIME,
    failures         INTEGER NOT NULL DEFAULT 0
);
INSERT INTO alert_channels_new (id, org_id, name, kind, target, config, min_severity, renotify_minutes, created_at, last_sent_at, last_error, last_error_at, failures)
SELECT id, org_id, name, kind, target, config, min_severity, renotify_minutes, created_at, last_sent_at, last_error, last_error_at, failures
FROM alert_channels;
DROP TABLE alert_channels;
ALTER TABLE alert_channels_new RENAME TO alert_channels;
CREATE UNIQUE INDEX alert_channels_name ON alert_channels (coalesce(org_id, 0), name);

-- A phone that signed in to an org with the app: the Expo push token it
-- registered, for the API token it holds (one phone per token and org),
-- and the app's name for the account, which pushes carry back so a tap
-- opens the right one. Revoking or deleting the token ends it.
CREATE TABLE phone_devices (
    id         INTEGER PRIMARY KEY,
    org_id     INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    token_id   INTEGER NOT NULL REFERENCES tokens (id) ON DELETE CASCADE,
    push_token TEXT NOT NULL,
    account    TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    UNIQUE (token_id, org_id)
);
CREATE INDEX phone_devices_org ON phone_devices (org_id);

-- Whether the org's first phone added its phones channel: once added, a
-- removed one stays removed.
ALTER TABLE orgs ADD COLUMN phones_channel_added BOOLEAN NOT NULL DEFAULT 0;
