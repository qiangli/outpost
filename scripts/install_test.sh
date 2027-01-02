#!/bin/sh
# Verify the installer without downloads or OS changes: service defaults and
# scope, the in-place upgrade of this user's outpost, and the report of another
# user's outpost.

set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
installer="$script_dir/install.sh"

expect_scope_rejected() {
	if out=$("$@" --user 2>&1); then
		echo "expected rejection: $*" >&2
		exit 1
	fi
	case "$out" in
		*'service scope requires service installation'*) ;;
		*) echo "unexpected output for $*: $out" >&2; exit 1 ;;
	esac
}

expect_scope_rejected "$installer"
expect_scope_rejected "$installer" --no-service
expect_scope_rejected "$installer" --service --no-service
expect_scope_rejected env SERVICE=1 "$installer" --no-service
expect_scope_rejected env SERVICE=1 NO_SERVICE=1 "$installer"
expect_scope_rejected env NO_SERVICE=1 "$installer"

fixture=$(mktemp -d)
# Every fake outpost process records its pid; none may outlive the test.
cleanup() {
    for pid in $(cat "$fixture/pids" 2>/dev/null); do kill -9 "$pid" 2>/dev/null || :; done
    rm -rf "$fixture"
}
trap cleanup EXIT HUP INT TERM
mkdir "$fixture/bin" "$fixture/payload" "$fixture/install dir" "$fixture/home" "$fixture/other"
cat >"$fixture/bin/curl" <<'EOF'
#!/bin/sh
printf '%s\n' "$2" >>"$FIXTURE/urls"
cp "$FIXTURE/${2##*/}" "$4"
EOF
# The installing user is uid 1000; uid 2000 is another user, "avery".
cat >"$fixture/bin/id" <<'EOF'
#!/bin/sh
case "$*" in
    -u) echo 1000 ;;
    -un) echo tester ;;
    '-un 2000') echo avery ;;
    *) exit 1 ;;
esac
EOF
# Only the fixture's own processes are visible, as uid 1000, plus the lines a
# test adds for another user. The filter reaches awk through the environment:
# on awk's command line, the install directory would make awk's own process
# line match (on Linux the ps snapshot includes the pipeline reading it).
real_ps=$(command -v ps)
cat >"$fixture/bin/ps" <<EOF
#!/bin/sh
{ "$real_ps" -A -o uid= -o pid= -o args= 2>/dev/null || "$real_ps" -o user,pid,args; } |
    PS_UID="$(id -u)" PS_NAME="$(id -un)" PS_KEEP="$fixture/install dir/" \\
    awk '(\$1 == ENVIRON["PS_UID"] || \$1 == ENVIRON["PS_NAME"]) && index(\$0, ENVIRON["PS_KEEP"]) { \$1 = 1000; print }'
cat "$fixture/ps-extra" 2>/dev/null || :
EOF
cat >"$fixture/bin/sudo" <<'EOF'
#!/bin/sh
printf 'sudo <%s> <%s> <%s> <%s> <%s>\n' "$@" >>"$FIXTURE/calls"
exit "${SUDO_RESULT:-0}"
EOF
# The product installer: records its call and installs the archive's outpost.
# Like the real one, it cannot upgrade an outpost it finds in the directory
# while it cannot tell whether that outpost is running.
cat >"$fixture/payload/bashy" <<'EOF'
#!/bin/sh
printf 'bashy' >>"$FIXTURE/calls"
printf ' <%s>' "$@" >>"$FIXTURE/calls"
printf '\n' >>"$FIXTURE/calls"
ls "$(dirname "$0")" >"$FIXTURE/members"
[ "${BASHY_RESULT:-0}" = 0 ] || exit "$BASHY_RESULT"
[ ! -e "$4/outpost" ] || { echo 'failed while checking for a running outpost process' >&2; exit 1; }
cp "$(dirname "$0")/outpost" "$4/outpost"
EOF
# fake_outpost FILE VERSION-LINE: an outpost that reports VERSION-LINE and, as a
# daemon or supervisor, runs until it is told to stop.
fake_outpost() {
    cat >"$1" <<EOF
#!/bin/sh
case "\$1" in
    version) echo '$2' ;;
    start|supervisord)
        echo "\$\$" >>"\$FIXTURE/pids"
        echo "$2: \$1" >>"\$FIXTURE/started"
        trap 'exit 0' TERM
        while :; do sleep 1; done ;;
esac
EOF
    chmod +x "$1"
}
new_line='outpost v2.0.0 (b62f4a6, 2026-12-02)'
old_line='a32ccba (go1.27.4) built 2026-11-22T00:00:00Z'
fake_outpost "$fixture/payload/outpost" "$new_line"
chmod +x "$fixture/bin/"* "$fixture/payload/bashy"
touch "$fixture/payload/bash" "$fixture/payload/sh" \
    "$fixture/payload/bash.real" "$fixture/payload/sh.real"
case $(uname -s) in Darwin) os=darwin ;; Linux) os=linux ;; esac
case $(uname -m) in arm64|aarch64) arch=arm64 ;; *) arch=amd64 ;; esac
asset=bashy-$os-$arch.tar.gz
tar -czf "$fixture/$asset" -C "$fixture/payload" bashy outpost bash sh bash.real sh.real
checksum=$(if command -v sha256sum >/dev/null; then sha256sum "$fixture/$asset"; else shasum -a 256 "$fixture/$asset"; fi)
printf '%s  %s\n' "${checksum%% *}" "$asset" >"$fixture/checksums.txt"
exe="$fixture/install dir/outpost"

run_install() {
    : >"$fixture/calls"
    : >"$fixture/urls"
    FIXTURE="$fixture" HOME="$fixture/home" PATH="$fixture/bin:$PATH" SERVICE= NO_SERVICE= \
        BASHY_RELEASE_CHECKSUMS="${BASHY_RELEASE_CHECKSUMS:-}" \
        "$installer" --version fixture --dir "$fixture/install dir" "$@" >"$fixture/out" 2>&1
}
fail() {
    echo "$1" >&2
    cat "$fixture/out" >&2
    exit 1
}
expect_out() { grep -qF -- "$1" "$fixture/out" || fail "installer output lacks: $1"; }
# fresh: no outpost installed or running, no other user.
fresh() {
    for pid in $(cat "$fixture/pids" 2>/dev/null); do kill -9 "$pid" 2>/dev/null || :; done
    rm -f "$exe" "$exe.previous" "$fixture/started" "$fixture/pids" "$fixture/ps-extra"
}
# old_outpost [SUBCOMMAND...]: this user's older outpost, with each SUBCOMMAND
# running detached, as a service manager would run it.
old_outpost() {
    fresh
    fake_outpost "$exe" "$old_line"
    for sub in "$@"; do
        (FIXTURE="$fixture" "$exe" "$sub" >/dev/null 2>&1 &)
        until grep -qxF "$old_line: $sub" "$fixture/started" 2>/dev/null; do sleep 1; done
    done
}
running() { PATH="$fixture/bin:$PATH" ps | wc -l | tr -d ' '; }

install_call="bashy <self> <install> <--dir> <$fixture/install dir>"
installed_dir=$(CDPATH= cd -- "$fixture/install dir" && pwd -P)
boot_call="sudo <--> <$installed_dir/outpost> <service> <install> <--system>"
run_install || fail 'fresh install failed'
[ "$(cat "$fixture/calls")" = "$install_call" ]
expect_out 'Installed outpost v2.0.0.'
# The Linux launcher/payload pairs reach self install beside bashy.
for member in bash.real sh.real; do
    grep -qx "$member" "$fixture/members" || { echo "installer dropped $member" >&2; exit 1; }
done
for scope in default system; do
    set -- --service
    if [ "$scope" = system ]; then set -- "$@" --system; fi
    fresh
    run_install "$@" || fail "install --service ($scope) failed"
    [ "$(cat "$fixture/calls")" = "$(printf '%s\n' "$install_call" "$boot_call")" ]
done
fresh
run_install --service --user || fail 'install --service --user failed'
[ "$(cat "$fixture/calls")" = "$install_call <--service> <--user>" ]
fresh
# (A variable set for a function call can outlive it, so each is unset after.)
if SUDO_RESULT=1 run_install --service; then
    echo 'expected failed boot registration to fail the installer' >&2
    exit 1
fi
unset SUDO_RESULT

# An older outpost of this user, running under its supervisor, is upgraded in
# place: stopped, replaced, restarted, and the new version verified.
old_outpost supervisord start
old_pids=$(cat "$fixture/pids")
run_install || fail 'upgrade of a running outpost failed'
expect_out "Upgrading this user's outpost a32ccba in $fixture/install dir."
expect_out 'Stopping the running outpost.'
expect_out 'Upgraded outpost a32ccba to v2.0.0 and restarted it.'
for pid in $old_pids; do
    if kill -0 "$pid" 2>/dev/null; then fail "old outpost process $pid is still running"; fi
done
[ "$("$exe" version)" = "$new_line" ]
grep -qxF "$new_line: supervisord" "$fixture/started" || fail 'the new outpost was not restarted'
[ "$(running)" = 1 ] || fail "expected one outpost process after the upgrade, found $(running)"

# The same upgrade with a boot service requested leaves the start to it.
old_outpost start
run_install --service || fail 'upgrade with --service failed'
expect_out 'Upgraded outpost a32ccba to v2.0.0.'
[ "$(cat "$fixture/calls")" = "$(printf '%s\n' "$install_call" "$boot_call")" ]
[ "$(running)" = 0 ] || fail 'the installer started an outpost the service owns'

# An old outpost that is not running is replaced and stays stopped.
old_outpost
run_install || fail 'upgrade of a stopped outpost failed'
expect_out 'Upgraded outpost a32ccba to v2.0.0.'
[ "$("$exe" version)" = "$new_line" ]
[ "$(running)" = 0 ] || fail 'the installer started an outpost that was not running'

# A failed install puts the old outpost back and restarts it.
old_outpost start
if BASHY_RESULT=1 run_install; then
    echo 'expected a failed product install to fail the installer' >&2
    exit 1
fi
unset BASHY_RESULT
expect_out 'The previous outpost a32ccba is back in place.'
[ "$("$exe" version)" = "$old_line" ]
[ "$(running)" = 1 ] || fail 'the old outpost was not restarted'

# Another user's outpost is left alone, without removal commands or details.
fresh
fake_outpost "$fixture/other/outpost" 'outpost v1.0.0-rc.35 (1da616e, 2026-10-01)'
printf '2000 4242 %s supervisord\n2000 4243 %s start --admin-addr 127.0.0.1:18888\n' \
    "$fixture/other/outpost" "$fixture/other/outpost" >"$fixture/ps-extra"
run_install || fail "another user's outpost failed this user's install"
expect_out "Another user's outpost is on this computer. It was left alone."
expect_out "This does not affect your installation."
expect_out "Only that person or the computer's administrator should arrange its removal."
case "$(cat "$fixture/out")" in *"sudo kill"*|*"sudo rm"*|*"To remove it:"*) fail "removal commands printed" ;; esac
expect_out 'Installed outpost v2.0.0.'
[ "$(cat "$fixture/calls")" = "$install_call" ]
[ -x "$fixture/other/outpost" ]

# --- where the installer looks for other users' outposts ----------------------
# On macOS /home belongs to the automounter and opening it can block for
# minutes, so it is never searched there; on Linux it still is. The installer
# under test is a copy with /home replaced by a fixture directory.
mkdir -p "$fixture/homes/avery/.local/bin"
fake_outpost "$fixture/homes/avery/.local/bin/outpost" 'outpost v1.0.0-rc.35 (1da616e, 2026-10-01)'
real_installer=$installer
installer=$fixture/install-homes.sh
sed "s|/home/\*|$fixture/homes/*|g" "$real_installer" >"$installer"
chmod +x "$installer"
real_ls=$(command -v ls)
cat >"$fixture/bin/ls" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >>"$fixture/ls-log"
case "\$1" in -ln) echo "-rwxr-xr-x 1 2000 2000 1 file" ;; *) exec "$real_ls" "\$@" ;; esac
EOF
cp "$fixture/checksums.txt" "$fixture/checksums.one"
for system in Linux Darwin; do
    cat >"$fixture/bin/uname" <<EOF
#!/bin/sh
case "\$1" in -s) echo $system ;; *) exec "$(PATH=/usr/bin:/bin command -v uname)" "\$@" ;; esac
EOF
    chmod +x "$fixture/bin/ls" "$fixture/bin/uname"
    case $system in Linux) other=bashy-linux-$arch.tar.gz ;; Darwin) other=bashy-darwin-$arch.tar.gz ;; esac
    [ "$other" = "$asset" ] || cp "$fixture/$asset" "$fixture/$other"
    printf '%s  %s\n' "${checksum%% *}" "$other" >"$fixture/checksums.txt"
    fresh
    : >"$fixture/ls-log"
    run_install || fail "install on $system failed"
    if [ "$system" = Linux ]; then
        grep -qF "$fixture/homes/avery/.local/bin/outpost" "$fixture/ls-log" || fail 'Linux did not inspect /home fixture'
    elif grep -qF "$fixture/homes" "$fixture/ls-log"; then
        fail 'the installer searched /home on macOS'
    fi
done
rm -f "$fixture/bin/ls" "$fixture/bin/uname"
cp "$fixture/checksums.one" "$fixture/checksums.txt"
installer=$real_installer

# --- Ctrl-C and TERM ----------------------------------------------------------
# interrupted STEP SIGNAL: install over a running outpost and send the installer
# SIGNAL from inside its own child process: the first ps (nothing changed yet)
# or the product installer (the old outpost is already moved aside).
cat >"$fixture/launch" <<'EOF'
#!/bin/sh
echo "$$" >"$FIXTURE/installer-pid"
exec "$INSTALLER" "$@"
EOF
cat >"$fixture/interrupt" <<EOF
#!/bin/sh
cd "$fixture" || exit 1
[ "\$(cat interrupt-at 2>/dev/null)" = "\$1" ] || exit 0
rm -f interrupt-at
kill -"\$(cat interrupt-with)" "\$(cat installer-pid)"
EOF
chmod +x "$fixture/launch" "$fixture/interrupt"
for file in "$fixture/bin/ps" "$fixture/payload/bashy"; do
    step=${file##*/}
    { echo '#!/bin/sh'; echo "\"$fixture/interrupt\" $step"; sed 1d "$file"; } >"$file.new"
    cat "$file.new" >"$file"
    rm "$file.new"
done
tar -czf "$fixture/$asset" -C "$fixture/payload" bashy outpost bash sh bash.real sh.real
checksum=$(if command -v sha256sum >/dev/null; then sha256sum "$fixture/$asset"; else shasum -a 256 "$fixture/$asset"; fi)
printf '%s  %s\n' "${checksum%% *}" "$asset" >"$fixture/checksums.txt"
interrupted() {
    echo "$1" >"$fixture/interrupt-at"
    echo "$2" >"$fixture/interrupt-with"
    rc=0
    INSTALLER=$real_installer
    export INSTALLER
    installer=$fixture/launch
    run_install || rc=$?
    installer=$real_installer
    [ "$rc" = "$3" ] || fail "$2 during $1: exit $rc, expected $3"
}
old_outpost_kept() {
    [ "$("$exe" version)" = "$old_line" ] || fail "$2 during $1: the old outpost is not in place"
    [ ! -e "$exe.previous" ] || fail "$2 during $1: a moved-aside outpost was left behind"
    [ "$(running)" = 1 ] || fail "$2 during $1: expected one running outpost, found $(running)"
}
for pair in TERM:143 INT:130; do
    sig=${pair%:*}
    # A shell started with the signal ignored (a background job) cannot trap it.
    if (sh -c "kill -$sig \$\$"; exit $?) 2>/dev/null; then echo "install: $sig is ignored here, not tested" >&2; continue; fi
    old_outpost start
    old_pid=$(cat "$fixture/pids")
    interrupted ps "$sig" "${pair#*:}"
    old_outpost_kept ps "$sig"
    kill -0 "$old_pid" 2>/dev/null || fail "$sig before the upgrade stopped the running outpost"
    [ ! -s "$fixture/calls" ] || fail "$sig before the upgrade still ran the product installer"
    expect_out 'Nothing was changed.'
    old_outpost start
    interrupted bashy "$sig" "${pair#*:}"
    old_outpost_kept bashy "$sig"
    expect_out 'The previous outpost a32ccba is back in place.'
    # A first install cut off half-way does not claim that nothing changed.
    fresh
    interrupted bashy "$sig" "${pair#*:}"
    expect_out 'The install is not complete.'
done

# --- checksum verification (fakes only; nothing is downloaded) --------------
# A mismatch, a missing, duplicate or malformed entry, and a failed checksums
# fetch all stop before the archive is extracted or the product installer runs,
# and each refusal names its fix.
cp "$fixture/checksums.txt" "$fixture/checksums.good"
good_hash=$(awk '{print $1}' "$fixture/checksums.good")
expect_refused() {
    expect_out "$1"
    expect_out 'Fix:'
    [ ! -s "$fixture/calls" ] || fail 'the product installer ran despite a refused archive'
    [ ! -e "$exe" ] || fail 'a refused archive was installed'
}
fresh
printf '%s  %s\n' '0000000000000000000000000000000000000000000000000000000000000000' "$asset" >"$fixture/checksums.txt"
if run_install; then echo 'expected a checksum mismatch to fail' >&2; exit 1; fi
expect_refused 'archive sha256 mismatch'
expect_out "expected 0000000000000000000000000000000000000000000000000000000000000000"
cp "$fixture/checksums.good" "$fixture/checksums.txt"
fresh
printf '%s  %s\n' "$good_hash" 'bashy-other.tar.gz' >"$fixture/checksums.txt"
if run_install; then echo 'expected a missing checksum entry to fail' >&2; exit 1; fi
expect_refused 'does not list exactly one SHA-256 entry'
cp "$fixture/checksums.good" "$fixture/checksums.txt"
fresh
cat "$fixture/checksums.good" "$fixture/checksums.good" >"$fixture/checksums.txt"
if run_install; then echo 'expected a duplicate checksum entry to fail' >&2; exit 1; fi
expect_refused 'does not list exactly one SHA-256 entry'
cp "$fixture/checksums.good" "$fixture/checksums.txt"
fresh
printf '%s  %s\n' 'not-a-sha256' "$asset" >"$fixture/checksums.txt"
if run_install; then echo 'expected a malformed checksum entry to fail' >&2; exit 1; fi
expect_refused 'is malformed'
cp "$fixture/checksums.good" "$fixture/checksums.txt"
fresh
mv "$fixture/checksums.txt" "$fixture/checksums.away"
if run_install; then echo 'expected a failed checksums download to fail' >&2; exit 1; fi
expect_refused 'failed to download checksums.txt for release fixture'
mv "$fixture/checksums.away" "$fixture/checksums.txt"
# An uppercase digest with the * binary marker is a valid checksums.txt entry.
fresh
printf '%s  *%s\n' "$(printf '%s' "$good_hash" | tr 'a-f' 'A-F')" "$asset" >"$fixture/checksums.txt"
run_install || fail 'an uppercase *marker checksum entry was refused'
expect_out 'Installed outpost v2.0.0.'
cp "$fixture/checksums.good" "$fixture/checksums.txt"
# With BASHY_RELEASE_CHECKSUMS=github a mirror supplies only the archive: one
# whose archive and checksums agree with each other but not with the public
# release is refused, and the checksums came from GitHub over HTTPS.
mkdir -p "$fixture/mirror/fixture"
touch "$fixture/payload/extra"
tar -czf "$fixture/mirror/fixture/$asset" -C "$fixture/payload" bashy outpost bash sh bash.real sh.real extra
mirror_hash=$(if command -v sha256sum >/dev/null; then sha256sum "$fixture/mirror/fixture/$asset"; else shasum -a 256 "$fixture/mirror/fixture/$asset"; fi)
printf '%s  %s\n' "${mirror_hash%% *}" "$asset" >"$fixture/mirror/fixture/checksums.txt"
fresh
if BASHY_RELEASE_CHECKSUMS=github run_install --base-url "$fixture/mirror"; then echo 'expected a mirror archive that disagrees with the public checksums to fail' >&2; exit 1; fi
expect_refused 'archive sha256 mismatch'
grep -qxF 'https://github.com/qiangli/bashy/releases/download/fixture/checksums.txt' "$fixture/urls" \
    || fail 'checksums were not fetched from the public release over HTTPS in mirror mode'
unset BASHY_RELEASE_CHECKSUMS
# By default the mirror the person chose supplies its own checksums, and a
# misspelt BASHY_RELEASE_CHECKSUMS is refused with its fix.
fresh
run_install --base-url "$fixture/mirror" || fail 'the chosen mirror was refused'
expect_out 'Installed outpost v2.0.0.'
fresh
if BASHY_RELEASE_CHECKSUMS=bogus run_install --base-url "$fixture/mirror"; then echo 'expected a bad BASHY_RELEASE_CHECKSUMS to fail' >&2; exit 1; fi
expect_refused "BASHY_RELEASE_CHECKSUMS must be 'github' or 'mirror'"
unset BASHY_RELEASE_CHECKSUMS

echo "install: all tests passed"
