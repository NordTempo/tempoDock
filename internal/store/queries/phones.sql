-- name: SavePhoneDevice :exec
INSERT INTO phone_devices (org_id, token_id, push_token, account, created_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (token_id, org_id) DO UPDATE SET push_token = excluded.push_token, account = excluded.account;

-- name: DeletePhoneDevice :exec
DELETE FROM phone_devices WHERE token_id = +? AND org_id = +?;

-- name: DeletePhoneDeviceByID :exec
DELETE FROM phone_devices WHERE id = +?;

-- ListPhoneDevices is an org's phones, oldest first.
-- name: ListPhoneDevices :many
SELECT * FROM phone_devices WHERE org_id = +? ORDER BY id;

-- ClaimPhonesChannel marks that the org's phones channel was added and
-- says whether this call did it (1 row), so it is added once.
-- name: ClaimPhonesChannel :execrows
UPDATE orgs SET phones_channel_added = 1 WHERE id = +? AND NOT phones_channel_added;
