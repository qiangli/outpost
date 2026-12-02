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
    FIXTURE="$fixture" HOME="$fixture/home" PATH="$fixture/bin:$PATH" SERVICE= NO_SERVICE= \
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

# Another user's running outpost is named (user, version, port) with the one
# command that removes it, and is left alone: this user's install succeeds.
fresh
fake_outpost "$fixture/other/outpost" 'outpost v1.0.0-rc.35 (1da616e, 2026-10-01)'
printf '2000 4242 %s supervisord\n2000 4243 %s start --admin-addr 127.0.0.1:18888\n' \
    "$fixture/other/outpost" "$fixture/other/outpost" >"$fixture/ps-extra"
run_install || fail "another user's outpost failed this user's install"
expect_out "Another user's outpost is on this computer. It was left alone:"
expect_out "  user avery: outpost v1.0.0-rc.35, running (pid 4242 4243), admin port 18888, $fixture/other/outpost"
expect_out "  To remove it: sudo kill 4242 4243 && sudo rm -f -- '$fixture/other/outpost'"
expect_out 'Installed outpost v2.0.0.'
[ "$(cat "$fixture/calls")" = "$install_call" ]
[ -x "$fixture/other/outpost" ]

echo "install: all tests passed"
