# Install and update the CLI

Laptops and CI only need the client, `dock-cli-<os>-<arch>` (a quarter of
the size; see [CLI-only build](../cli.md#cli-only-build)). With your
server's address, the installer picks the version that server runs and
signs you in (`dock login`, a code you approve in the browser):

```sh
curl -fsSL https://dock.nordtempo.com/cli.sh | sh -s -- https://dock.example.com
```

The console shows this line with its own address, on the empty Overview
and the sign-in page. Without an address it installs the latest release
(`DOCK_VERSION=v0.56.0` for another). It checks the build against
`SHA256SUMS` and its signature and installs it as `dock` in
`~/.local/bin` (`/usr/local/bin` as root, or `DOCK_INSTALL_DIR`), and
prints the `PATH` line to add when that directory isn't on it. The
signature check needs OpenSSL 3; macOS ships LibreSSL, so there the script
warns and checks `SHA256SUMS` only, unless you `brew install openssl@3`
and put it first in `PATH`.

## Update the CLI

Once it is installed, `dock self-update` keeps it in step: it installs the
release the current context's server runs (or the latest, with
`--latest`, or a given one, with `--to v0.54.1`), checked against the
release's signed `SHA256SUMS`, in place of the running binary. It only
goes forward, to a signed release, on its own: for a server on an older
release than the CLI, or on one from before v0.56.0 (no signature, so a
warning), it stops and prints the `dock self-update --to <version>` that
installs it anyway. In a directory
only root can write to, such as `/usr/local/bin`, it prints the `sudo`
command to run, with the version pinned. Installed with Homebrew, use
`brew upgrade dock` instead.

```sh
dock self-update             # the server's version
dock self-update --dry-run   # what it would install, and where
```

`dock version` shows the CLI's version and the server's, and says to run
`dock self-update` when they differ. `dock login` warns too.

## Homebrew

With [Homebrew](https://brew.sh), on macOS or Linux:

```sh
brew install nordtempo/tap/dock
dock login https://dock.example.com
```

The tap's formula ([NordTempo/homebrew-tap](https://github.com/NordTempo/homebrew-tap))
is written by the release workflow, with each build's SHA-256 from the
signed `SHA256SUMS`; `brew upgrade` follows releases.

## Windows

In WSL (`wsl --install`), with the Linux line above. There is
no native Windows build.

## By hand

Download a build and check it against `SHA256SUMS`:

```sh
for f in dock-cli-darwin-arm64 SHA256SUMS; do
  curl -fsSLO "https://github.com/NordTempo/tempoDock/releases/download/v0.56.0/$f"
done
grep ' dock-cli-darwin-arm64$' SHA256SUMS | shasum -a 256 -c
install -m 0755 dock-cli-darwin-arm64 ~/.local/bin/dock
```

Checking by hand, check `SHA256SUMS` itself too: with its signature
([Verifying a release](../../SECURITY.md#verifying-a-release)), or with
`gh attestation verify dock-cli-darwin-arm64 --repo NordTempo/tempoDock`.

## Versions and signatures

A version is a release version (`v0.56.0`, `v0.56.0-rc.1`) or nothing is
downloaded, whoever names it. The latest release and a server's version
must be signed: a release from before v0.56.0, which has no signature,
installs only when you name it yourself with `DOCK_VERSION`, with a
warning. `DOCK_REQUIRE_SIGNATURE=1` installs nothing without a signature
checked on this machine: no such older release, and none where OpenSSL 3
is missing.
