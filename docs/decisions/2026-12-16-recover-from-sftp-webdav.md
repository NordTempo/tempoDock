# Recover a lost server from SFTP and WebDAV backups

Status: accepted (decided by the agent, asked for by Saile)

## Context

[2026-12-15-sftp-webdav-backups](2026-12-15-sftp-webdav-backups.md) let
backups go to an SFTP server or a WebDAV folder, but left out the one
case backups are for: the server is gone. `install.sh
--restore-from-bucket` and `dock admin fetch-backup`
([0098](0098-recovering-a-lost-server.md)) read only a bucket, so a
control plane backed up to SFTP or WebDAV couldn't come back in one
command.

## Decision

`dock admin fetch-backup` reads all three kinds; install.sh passes its
environment through, so `--restore-from-bucket` does too. `dock admin
recover` already ran in the restored daemon, which mounts rclone for any
kind.

| Topic | Decision |
|---|---|
| Naming the repository | `DOCK_RESTORE_REPOSITORY` takes the name `dock backup status` shows: `sftp://user@host[:port]/<folder>` or `webdav:https://host/<path>/<folder>`, besides `s3:...`. The user of an SFTP server is in the name; port 22 is the default |
| Signing in | `DOCK_RESTORE_SFTP_PASSWORD` or `DOCK_RESTORE_SFTP_KEY_FILE` (a file, so the key isn't in the environment); `DOCK_RESTORE_WEBDAV_USER` and `DOCK_RESTORE_WEBDAV_PASSWORD`. What is missing is asked on a terminal, which first asks the kind (Enter for a bucket, as before) |
| SFTP host key | Never taken unasked, and pinned before anything signs in, so no password or key reaches a server whose key wasn't checked: the fetch asks for the host key alone first (an SSH handshake that stops before sign-in). `DOCK_RESTORE_SFTP_HOST_KEY` takes the key or its SHA256 fingerprint, as providers publish it (padding allowed). A fingerprint is matched against the server's key of the type named before it ("ED25519 SHA256:..."), or each type in turn for a bare one, since a server shows the type it prefers unless asked. Without it a terminal shows the fingerprint and asks for a yes; with no terminal (`--yes`) the fetch stops and names the fingerprint to check and set. The key the daemon pinned is in the lost database, so nothing else knows it |
| Signing in first | With the key pinned, the fetch signs in with the daemon's own checks (SSH and an SFTP session, WebDAV PROPFIND) before any container runs, so a wrong host, user, password or key fails with one plain line, not restic's output; a refused sign-in is an auth error, as refused bucket keys are |
| rclone | As in jobs: the rclone image's binary is copied into a fresh volume, mounted read-only into the restic container at `/dock-rclone`, and the volume is removed after. `--rclone-image` names another image, like `--restic-image` |
| Flag name | `--restore-from-bucket` stays: renaming breaks scripts and docs for a word. The guide and help say it reads any backup storage |
| Drill | e2e/recover.sh gains `RECOVER_FROM=sftp`: the same drill against `rclone serve sftp` on the slot network, the host key given by fingerprint. The default stays a bucket |
