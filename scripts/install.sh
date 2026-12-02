#!/bin/sh
# Compatibility bootstrap: one verified bashy archive, then the product installer.
# Existing INSTALL_DIR / DHNT_BIN_DIR / OUTPOST_VERSION / SERVICE / NO_SERVICE / REPO work.
# BASHY_RELEASE_BASE (or --base-url) names a local mirror laid out like the GitHub
# release download base: <base>/latest (the tag), <base>/<tag>/<asset>,
# <base>/<tag>/checksums.txt. It may be an http(s) URL or a local directory. The
# mirror then supplies the archive AND its checksums (it is the trust anchor on
# that LAN); BASHY_RELEASE_CHECKSUMS=github keeps the upstream digests instead.
#
# An outpost this user already has in INSTALL_DIR (any older release, running or
# not) is upgraded in place: stopped, replaced, restarted, and its version
# checked. Another user's outpost is reported and never touched.
set -eu
REPO=${REPO:-qiangli/bashy}
mirror=${BASHY_RELEASE_BASE:-}
INSTALL_DIR=${INSTALL_DIR:-${DHNT_BIN_DIR:-$HOME/.local/bin}}
release=${BASHY_VERSION:-${OUTPOST_VERSION:-}}
# Default: no service - outpost stays dormant until `bashy login` (the
# `bashy self install` contract). Opt in with --service or SERVICE=1;
# --no-service and NO_SERVICE=1 force the default.
service=0
[ -z "${SERVICE:-}" ] || service=1
[ -z "${NO_SERVICE:-}" ] || service=0
scope=
while [ "$#" -gt 0 ]; do
    case "$1" in
        --dir|--version|--base-url) [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
            case "$1" in --dir) INSTALL_DIR=$2 ;; --version) release=$2 ;; *) mirror=$2 ;; esac; shift 2 ;;
        --service) service=1; shift ;;
        --no-service) service=0; shift ;;
        --user|--system) [ -z "$scope" ] || [ "$scope" = "$1" ] || { echo '--user and --system conflict' >&2; exit 2; }; scope=$1; shift ;;
        *) echo "unsupported option: $1 (use --dir, --version, --base-url, --service, --no-service, --user, --system)" >&2; exit 2 ;;
    esac
done
if [ "$service" = 0 ] && [ -n "$scope" ]; then echo 'service scope requires service installation' >&2; exit 2; fi
if [ "$service" = 1 ] && [ "$(id -u)" = 0 ]; then
    echo 'Run the installer as the regular account that will run Outpost.' >&2
    exit 1
fi
case "$(uname -s)" in Darwin) os=darwin ;; Linux) os=linux ;; *) echo 'unsupported OS; Windows uses install.ps1' >&2; exit 1 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) echo 'unsupported architecture' >&2; exit 1 ;; esac
if command -v curl >/dev/null 2>&1; then
    fetch() { curl -fsSL "$1" -o "$2"; }
elif command -v wget >/dev/null 2>&1; then
    fetch() { wget -q -O "$2" "$1"; }
else echo 'need curl or wget' >&2; exit 1; fi
tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT HUP INT TERM
# mirror_fetch PATH DEST: read <mirror>/PATH over http(s) or from a directory.
case "$mirror" in
    '') mirror_fetch() { echo 'no mirror configured' >&2; exit 1; } ;;
    http://*|https://*) mirror_fetch() { fetch "${mirror%/}/$1" "$2"; } ;;
    *) [ -d "$mirror" ] || { echo "mirror directory not found: $mirror" >&2; exit 1; }
       mirror_fetch() { cp -- "${mirror%/}/$1" "$2"; } ;;
esac
if [ -z "$release" ] || [ "$release" = latest ]; then
    if [ -n "$mirror" ]; then
        mirror_fetch latest "$tmpdir/latest"
        release=$(tr -d '[:space:]' < "$tmpdir/latest")
    else
        fetch "https://api.github.com/repos/$REPO/releases/latest" "$tmpdir/release.json"
        release=$(sed -n 's/.*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' "$tmpdir/release.json" | head -n 1)
    fi
fi
case "$release" in ''|*[!A-Za-z0-9._-]*) echo 'invalid release tag' >&2; exit 1 ;; esac
asset="bashy-$os-$arch.tar.gz"
base="https://github.com/$REPO/releases/download/$release"
if [ -n "$mirror" ]; then
    mirror_fetch "$release/$asset" "$tmpdir/$asset"
    if [ "${BASHY_RELEASE_CHECKSUMS:-mirror}" = github ]; then
        fetch "$base/checksums.txt" "$tmpdir/checksums.txt"
    else
        mirror_fetch "$release/checksums.txt" "$tmpdir/checksums.txt"
    fi
else
    fetch "$base/$asset" "$tmpdir/$asset"
    fetch "$base/checksums.txt" "$tmpdir/checksums.txt"
fi
expected=$(awk -v asset="$asset" '$2==asset {print $1}' "$tmpdir/checksums.txt")
[ "${#expected}" = 64 ] || { echo 'missing or duplicate archive checksum' >&2; exit 1; }
if command -v sha256sum >/dev/null 2>&1; then actual=$(sha256sum "$tmpdir/$asset" | awk '{print $1}'); else actual=$(shasum -a 256 "$tmpdir/$asset" | awk '{print $1}'); fi
[ "$actual" = "$expected" ] || { echo 'archive sha256 mismatch' >&2; exit 1; }
# Extract the whole verified archive (as install.ps1 does): on Linux, bash and sh
# are launchers whose payloads (bash.real, sh.real) ship beside them, and
# `bashy self install` probes every member before installing the product.
tar -xzf "$tmpdir/$asset" -C "$tmpdir"
# ---- outposts already on this computer ---------------------------------------
exe=$INSTALL_DIR/outpost
real_exe=$exe
if [ -d "$INSTALL_DIR" ]; then real_exe=$(CDPATH= cd -- "$INSTALL_DIR" && pwd -P)/outpost; fi
me_uid=$(id -u)
me_name=$(id -un 2>/dev/null || echo "$me_uid")
is_me() { [ "$1" = "$me_uid" ] || [ "$1" = "$me_name" ]; }
admin_addr=${OUTPOST_ADMIN_ADDR:-127.0.0.1:17777}

# outpost_version FILE: the release tag (or build commit) FILE reports. Plain
# `version` is the one form every release understands.
outpost_version() {
    v=$("$1" version 2>/dev/null | head -n 1 |
        sed -nE 's/^(outpost( version)? )?(v[0-9][0-9A-Za-z.+-]*|[0-9a-f]{7,40})([- (].*)?$/\3/p') || :
    printf '%s\n' "${v:-unknown}"
}
quote() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"; }

# outpost_processes: "uid pid args" for every outpost daemon or supervisor. A ps
# without a uid column (BusyBox) gives the user name in its place.
outpost_processes() {
    { ps -A -o uid= -o pid= -o args= 2>/dev/null || ps -o user,pid,args 2>/dev/null || :; } |
        while read -r uid pid args; do
            case "$pid" in ''|*[!0-9]*) continue ;; esac
            case "$args" in
                */outpost\ start*|*/outpost\ supervisord*|outpost\ start*|outpost\ supervisord*)
                    printf '%s %s %s\n' "$uid" "$pid" "$args" ;;
            esac
        done
}
# my_pids [supervisord|start]: this user's outpost processes run from INSTALL_DIR.
my_pids() {
    outpost_processes | while read -r uid pid args; do
        is_me "$uid" || continue
        case "$args" in
            *"$exe ${1:-}"*|*"$real_exe ${1:-}"*) printf '%s ' "$pid" ;;
        esac
    done
}
# wait_until SECONDS CMD...: poll once a second until CMD succeeds.
wait_until() {
    left=$1; shift
    while ! "$@"; do
        left=$((left - 1))
        [ "$left" -gt 0 ] || return 1
        sleep 1
    done
}
none_alive() { for p in "$@"; do if kill -0 "$p" 2>/dev/null; then return 1; fi; done; }
is_running() { [ -n "$(my_pids)" ]; }
# stop_pids PID...: ask, wait, then insist.
stop_pids() {
    [ "$#" -gt 0 ] || return 0
    kill "$@" 2>/dev/null || :
    if ! wait_until 10 none_alive "$@"; then
        kill -9 "$@" 2>/dev/null || :
        wait_until 5 none_alive "$@" || :
    fi
}
# service_registered: a boot or login service of this computer launches $exe.
service_registered() {
    for unit in "$HOME/Library/LaunchAgents/io.dhnt.outpost.plist" /Library/LaunchDaemons/io.dhnt.outpost.plist \
        "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/outpost.service" /etc/systemd/system/outpost.service; do
        if [ -r "$unit" ] && { grep -qF -- "$exe" "$unit" || grep -qF -- "$real_exe" "$unit"; }; then return 0; fi
    done
    return 1
}
# start_outpost: bring back what was running (was_supervised, was_running).
start_outpost() {
    if [ "$was_supervised" = 1 ] && service_registered && wait_until 30 is_running; then return 0; fi
    if ! is_running; then
        sub=start
        if [ "$was_supervised" = 1 ]; then sub=supervisord; fi
        nohup "$exe" "$sub" >/dev/null 2>&1 &
    fi
    wait_until 15 is_running
}

# Another user's outpost: name it, leave it alone, say how to remove it.
report_other_users() {
    others=$tmpdir/others
    : >"$others"
    outpost_processes | while read -r uid pid args; do
        if is_me "$uid"; then continue; fi
        path=${args%%/outpost start*}
        if [ "$path" = "$args" ]; then path=${args%%/outpost supervisord*}; fi
        if [ "$path" = "$args" ]; then path=; else path=$path/outpost; fi
        port=
        case "$args" in *--admin-addr[=\ ]*) port=${args##*--admin-addr[= ]}; port=${port%% *}; port=${port##*:} ;; esac
        printf '%s\t%s\t%s\t%s\n' "$uid" "$pid" "$port" "$path" >>"$others"
    done
    for file in /home/*/.local/bin/outpost /Users/*/.local/bin/outpost; do
        [ -f "$file" ] || continue
        uid=$(owner_uid "$file")
        if [ -z "$uid" ] || [ "$uid" = "$me_uid" ] || grep -qF -- "	$file" "$others"; then continue; fi
        printf '%s\t\t\t%s\n' "$uid" "$file" >>"$others"
    done
    [ -s "$others" ] || return 0
    echo "Another user's outpost is on this computer. It was left alone:"
    cut -f1 "$others" | sort -u | while read -r uid; do
        user=$(id -un "$uid" 2>/dev/null || echo "uid $uid")
        pids=$(awk -F'\t' -v u="$uid" '$1==u && $2!="" {printf "%s ", $2}' "$others")
        port=$(awk -F'\t' -v u="$uid" '$1==u && $3!="" {print $3; exit}' "$others")
        path=$(awk -F'\t' -v u="$uid" '$1==u && $4!="" {print $4; exit}' "$others")
        version=unknown
        if [ -n "$path" ] && [ -x "$path" ]; then version=$(outpost_version "$path"); fi
        state='not running'
        remove=
        if [ -n "$pids" ]; then
            state="running (pid ${pids% }), admin port ${port:-${admin_addr##*:} (the default)}"
            remove="sudo kill ${pids% }"
        fi
        if [ -n "$path" ]; then remove="${remove:+$remove && }sudo rm -f -- $(quote "$path")"; fi
        printf '  user %s: outpost %s, %s%s\n' "$user" "$version" "$state" "${path:+, $path}"
        printf '  To remove it: %s\n' "$remove"
    done
}
owner_uid() { ls -ln -- "$1" 2>/dev/null | awk '{print $3; exit}'; }
report_other_users || :

# This user's outpost in INSTALL_DIR. The old binary is moved aside first, so
# nothing can relaunch it while it is stopped and replaced; it comes back if the
# install fails.
old_version=
was_running=0
was_supervised=0
if [ -f "$exe" ]; then
    old_version=$(outpost_version "$exe")
    supervisors=$(my_pids supervisord)
    if [ -n "$supervisors" ]; then was_supervised=1; fi
    if is_running; then was_running=1; fi
    echo "Upgrading this user's outpost $old_version in $INSTALL_DIR."
    mv -f -- "$exe" "$exe.previous"
    if [ "$was_running" = 1 ]; then
        echo 'Stopping the running outpost.'
        # The supervisor first: it stops its own daemon and monitor cleanly.
        # shellcheck disable=SC2086
        stop_pids $supervisors
        # shellcheck disable=SC2046
        stop_pids $(my_pids)
    fi
fi
set -- self install --dir "$INSTALL_DIR"
if [ "$scope" = --user ]; then
    set -- "$@" --service --user
fi
if ! "$tmpdir/bashy" "$@"; then
    if [ -n "$old_version" ]; then
        mv -f -- "$exe.previous" "$exe"
        if [ "$was_running" = 1 ]; then start_outpost || :; fi
        echo "The install failed. The previous outpost $old_version is back in place." >&2
    fi
    exit 1
fi
new_version=$(outpost_version "$exe")
if [ ! -f "$exe" ] || [ "$new_version" != "$(outpost_version "$tmpdir/outpost")" ]; then
    echo "The installed outpost reports $new_version, not the release that was downloaded ($release)." >&2
    exit 1
fi
if [ -n "$old_version" ]; then
    # A requested service registration below starts the new outpost itself.
    if [ "$was_running" = 1 ] && [ "$service" = 0 ]; then
        if ! start_outpost; then
            echo "outpost $new_version is installed, but it did not start again. Start it with: $(quote "$exe") start" >&2
            exit 1
        fi
        echo "Upgraded outpost $old_version to $new_version and restarted it."
    else
        echo "Upgraded outpost $old_version to $new_version."
    fi
else
    echo "Installed outpost $new_version."
fi
if [ "$service" = 1 ] && [ "$scope" != --user ]; then
    # Register the installed executable via sudo, including with older releases
    # whose self install command does not elevate system service registration.
    installed_dir=$(CDPATH= cd -- "$INSTALL_DIR" && pwd -P)
    sudo -- "$installed_dir/outpost" service install --system
fi
case ":$PATH:" in *":$INSTALL_DIR:"*) ;; *) printf 'Add %s to PATH.\n' "$INSTALL_DIR" ;; esac
