# Installing outpost

Install bashy to get bashy and outpost together. The canonical install commands,
Homebrew and Scoop channels, Linux package and tarball options, and current
unsigned-binary guidance are in the [outpost README](../README.md#install).

The macOS/Linux script installer downloads the matching bashy release archive
and `checksums.txt` from the same public GitHub release over HTTPS (never
from the hub), verifies the archive against that checksum list, and only then
runs `bashy self install`. A download that fails, a checksum list that does
not list the archive exactly once, a malformed entry, or a mismatch all stop
the installer before anything is extracted or installed, and each refusal
names its cause and its fix. A mirror named with `BASHY_RELEASE_BASE` or
`--base-url` supplies the archive and, by default, its checksums too (you chose
that mirror, and it may be an offline LAN); set
`BASHY_RELEASE_CHECKSUMS=github` to verify the mirror's archive against the
public release's checksums instead.

`https://dhnt.io/install.sh` only redirects to `scripts/install.sh` in the
outpost repository on GitHub. To verify the script itself against a tagged
release before running it, compare what the redirect serves with the file
at that tag (pick the release tag you intend to install):

```sh
tag=v1.2.3   # replace with the release tag you intend to install
curl -fsSL https://dhnt.io/install.sh -o install.sh
curl -fsSL "https://raw.githubusercontent.com/qiangli/outpost/$tag/scripts/install.sh" -o install.sh.release
cmp install.sh install.sh.release && echo "install.sh matches $tag"
sh install.sh --version "$tag"
```

`cmp` printing nothing (and the `matches` line appearing) means the two
files are identical. If they differ, do not run the first file: run the
release copy with `sh install.sh.release --version "$tag"` instead, or
pick the tag whose `scripts/install.sh` matches what you downloaded.
The Windows
PowerShell installer follows the same checksum-verified flow for the Windows
zip. By default both leave outpost installed but dormant until `bashy login`;
`--service` / `-Service` (or `SERVICE=1`) also registers the Outpost supervisor
to start at boot. The OS starts it after a reboot without a user login and
restarts it if it exits.

Environment overrides supported by the compatibility scripts:

| Variable | Effect |
|----------|--------|
| `INSTALL_DIR` | Install directory. |
| `BASHY_VERSION` or `OUTPOST_VERSION` | Pin a release tag. |
| `SERVICE` | When set, also register the outpost service/task (same as `--service` / `-Service`). |
| `NO_SERVICE` | When set, skip service/task installation (the default; overrides `SERVICE`). |
| `REPO` | Use an alternate bashy repository. |

On macOS and Linux, run the installer as the intended service account.
Only boot registration uses `sudo`. On Windows, run the installer from an
elevated PowerShell under the intended service account. After bootstrap,
`outpost doctor` reports `service: boot` and confirms daemon health once the
daemon starts.

To explicitly select user scope, pass `--service --user` or `-Service -User`.
User scope requires a login on macOS and Windows. On Linux, Outpost enables
linger so the user service can start at boot.

Running the installer again upgrades the outpost you already have in the
install directory, whatever release it is and whether or not it is running:
it stops it, replaces it, starts it again the way it was running, and checks
the installed version. The old binary is kept beside the new one as
`outpost.previous`, and comes back if the install fails. An outpost that
belongs to another user of the computer is never touched: the installer names
it (user, version, admin port) and prints the one command that removes it.

v1.0 macOS and Windows binaries are not yet code-signed. Script and package
manager installs do not set browser quarantine/Mark-of-the-Web; a browser
downloaded archive can prompt at first launch. Windows Smart App Control or
Defender may still evaluate or block an unsigned executable according to the
host's security policy. DHNT Inc.-signed builds arrive in v1.0.x.

### Windows Defender

Smart App Control and Defender can evaluate unsigned executables under the
machine's security policy. v1.0 macOS and Windows binaries are unsigned;
DHNT Inc.-signed builds arrive in v1.0.x. If Defender identifies a release
binary, report it at <https://submit.microsoft.com> and follow the machine
administrator's policy rather than disabling protection globally.

## Developers: `go install`

If you already have a Go 1.25+ toolchain:

```sh
go install github.com/qiangli/outpost/cmd/outpost@latest
# or pin to a tag
go install github.com/qiangli/outpost/cmd/outpost@v0.3.0
```

The resulting binary lands in `$GOBIN` (or `$GOPATH/bin`, or `$HOME/go/bin`) — make sure that directory is on `PATH`.

**Linux OS-password authentication**: works out of the box in the official
`CGO_ENABLED=0` releases — no source build, no `libpam-dev`, no CGO. The Linux
authenticator is pure Go: it shells out to the setuid `unix_chkpwd` PAM helper
and, if that rejects a valid password (Ubuntu 26.04 / PAM 1.7.0 ship a broken
one), falls back to reading `/etc/shadow` and verifying the crypt(3) hash
directly. The shadow fallback needs the outpost process to be able to read
`/etc/shadow` (shadow-group membership, or running as root); when it can't,
only the `unix_chkpwd` path is available. Accounts backed by LDAP/SSSD/AD
rather than local `/etc/shadow` should use `AUTH_URL`-mode authentication.

`go install` builds do not include the `releaseTag` ldflag stamp that GitHub Releases bake in, so `outpost version` will report the commit short-sha rather than `vX.Y.Z`. Use `outpost version --json` for the full provenance.

**Self-upgrade behaviour**: `go install` builds don't write the `.outpost-installed-via` marker file, and upgrades always apply (there is no `update_mode` opt-out — see `outpost docs settings`). A dirty working tree still refuses cloudbox-pushed upgrades, so commit before releasing from a dev host.

## Verifying an install

After any of the above:

```sh
outpost version --json   # full BuildInfo struct
outpost status           # paired-yet? builtins on? apps registered?
outpost docs install     # this page, embedded in the binary
```

## Pairing

The install puts outpost on disk and (optionally) starts it. It does not pair you with a portal — that's an explicit step:

```sh
# CLI one-shot (paste the code your portal shows):
outpost register --server https://ai.dhnt.io --code <CODE> --name <hostname>

# or, if outpost is already running unpaired, open the admin URL it
# printed to stdout — the SPA has a "Pair" tab that walks through it.
```

The admin UI is loopback-only by default (`127.0.0.1:17777`). Pairing triggers a self-restart so the matrix tunnel can come up against the cloud portal.

## Uninstalling

There is no `outpost uninstall` subcommand yet (tracked for a later release). Manual steps:

**macOS**:
```sh
launchctl bootout gui/$(id -u)/io.dhnt.outpost
rm ~/Library/LaunchAgents/io.dhnt.outpost.plist
rm "$HOME/.local/bin/outpost" "$HOME/.local/bin/.outpost-installed-via"
# Canonical XDG-style paths (used by all current installs):
rm -rf "$HOME/.config/matrix"                       # config (paired identity, tokens)
rm -rf "$HOME/.cache/outpost"                       # pidfile, upgrade ledger, shell history
# Legacy paths (only present on pre-migration installs; harmless if absent):
rm -rf "$HOME/Library/Application Support/matrix" "$HOME/Library/Caches/outpost"
```

**Linux**:
```sh
systemctl --user disable --now outpost.service
rm ~/.config/systemd/user/outpost.service
systemctl --user daemon-reload
rm "$HOME/.local/bin/outpost" "$HOME/.local/bin/.outpost-installed-via"
rm -rf "${XDG_CONFIG_HOME:-$HOME/.config}/matrix"
rm -rf "${XDG_CACHE_HOME:-$HOME/.cache}/outpost"
```

**Windows** (PowerShell):
```powershell
schtasks /Delete /TN outpost /F
Stop-Process -Name outpost -ErrorAction SilentlyContinue
Remove-Item -Recurse -Force "$env:LOCALAPPDATA\outpost"
# Canonical XDG-style path (used by all current installs):
Remove-Item -Recurse -Force "$env:USERPROFILE\.config\matrix"
# Legacy path (only present on pre-migration installs; harmless if absent):
Remove-Item -Recurse -Force "$env:APPDATA\matrix" -ErrorAction SilentlyContinue
```
