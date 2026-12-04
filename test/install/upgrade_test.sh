#!/bin/sh
# Upgrade tests for site/install.sh: an upgrade keeps the install's own
# settings and state, and refuses what it cannot carry over exactly. The real
# installer runs against stub curl/uname/launchctl/systemctl/docker in a
# scratch HOME, so nothing on the machine running it is touched. Run it in a
# throwaway container:
#   docker run --rm -v "$PWD":/src:ro alpine:3.20 sh /src/test/install/upgrade_test.sh
set -eu
SRC=${SRC:-/src}
W=$(mktemp -d)
fail() { echo "FAIL: $*"; [ -f "$HOME/out" ] && sed 's/^/  | /' "$HOME/out"; exit 1; }
pass() { echo "ok - $*"; }

# A fake release v9.9.9.
mkdir -p "$W/rel/pkg"
printf '#!/bin/sh\necho new-papaya\n' >"$W/rel/pkg/papaya"; chmod 755 "$W/rel/pkg/papaya"
for a in darwin_arm64 linux_amd64; do tar -czf "$W/rel/papaya_9.9.9_$a.tar.gz" -C "$W/rel/pkg" papaya; done
(cd "$W/rel" && sha256sum papaya_9.9.9_*.tar.gz >checksums.txt)

mkdir -p "$W/bin"
cat >"$W/bin/curl" <<EOF
#!/bin/sh
out=""; url=""
while [ \$# -gt 0 ]; do case \$1 in -o) out=\$2; shift ;; -*) ;; *) url=\$1 ;; esac; shift; done
f="$W/rel/\$(basename "\$url")"
[ -f "\$f" ] || exit 22
if [ -n "\$out" ]; then cp "\$f" "\$out"; else cat "\$f"; fi
EOF
cat >"$W/bin/uname" <<'EOF'
#!/bin/sh
case $1 in -m) echo "${FAKE_ARCH:-arm64}" ;; *) echo "${FAKE_OS:-Darwin}" ;; esac
EOF
cat >"$W/bin/launchctl" <<'EOF'
#!/bin/sh
echo "launchctl $*" >>"$HOME/calls"
[ "$1" = load ] && printf 'Papaya is running. Open it:\n\n    http://papaya.test.ts.net\n' >>"$HOME/Library/Logs/papaya.log"
exit 0
EOF
cat >"$W/bin/systemctl" <<'EOF'
#!/bin/sh
echo "systemctl $*" >>"$HOME/calls"; exit 0
EOF
cat >"$W/bin/journalctl" <<'EOF'
#!/bin/sh
printf 'Papaya is running\n\n    http://papaya.test.ts.net\n'
EOF
cat >"$W/bin/loginctl" <<'EOF'
#!/bin/sh
echo Linger=yes
EOF
cat >"$W/bin/sleep" <<'EOF'
#!/bin/sh
exit 0
EOF
# docker: containers live in $HOME/docker/<name>/ (env, mounts, labels, host, running, args).
cat >"$W/bin/docker" <<'EOF'
#!/bin/sh
D="$HOME/docker"; mkdir -p "$D"
echo "docker $*" >>"$HOME/calls"
case $1 in
	info | pull) exit 0 ;;
	ps) [ -f "$HOME/fail-ps" ] && exit 1; ls "$D" ;;
	inspect)
		[ -f "$HOME/fail-inspect" ] && { echo "inspect broke" >&2; exit 1; }
		t=$3; c="$D/$4"; [ -d "$c" ] || exit 1
		case $t in
			*compose.project*) cat "$c/labels" 2>/dev/null || echo "<no value>" ;;
			*NetworkMode*) cat "$c/host" 2>/dev/null || echo "default 0 false 0 0" ;;
			*"range .Config.Env"*) cat "$c/env" ;;
			*"len .Config.Env"*) cat "$c/envcount" 2>/dev/null || grep -c '' "$c/env" ;;
			*"range .Mounts"*) cat "$c/mounts" ;;
			*"len .Mounts"*) grep -c '' "$c/mounts" || true ;;
			*State.Running*) cat "$c/running" ;;
		esac ;;
	stop) echo false >"$D/$2/running" ;;
	start) echo true >"$D/$2/running" ;;
	rename) mv "$D/$2" "$D/$3" ;;
	rm) for a; do [ -d "$D/$a" ] && rm -rf "${D:?}/$a"; done; exit 0 ;;
	run)
		c="$D/papaya"; mkdir -p "$c"; echo "$*" >"$c/args"; : >"$c/env" ; : >"$c/mounts"
		while [ $# -gt 0 ]; do
			case $1 in --env-file) cp "$2" "$c/envfile" ;; --mount) echo "$2" >>"$c/mountargs" ;; esac; shift
		done
		if [ -f "$HOME/fail-run" ]; then echo false >"$c/running"; else echo true >"$c/running"; fi ;;
	logs) printf 'Papaya is running\n\n    http://papaya.test.ts.net\n' ;;
esac
EOF
chmod 755 "$W/bin/"*
export PATH="$W/bin:$PATH"

newhome() { export HOME="$W/$1"; mkdir -p "$HOME"; }
install_ok() { sh "$SRC/site/install.sh" --version v9.9.9 "$@" >"$HOME/out" 2>&1 || fail "installer exited non-zero"; }
install_refuses() { if sh "$SRC/site/install.sh" --version v9.9.9 "$@" >"$HOME/out" 2>&1; then fail "installer should have refused"; fi; }
# An existing container named papaya, as the installer makes it.
old_container() {
	c="$HOME/docker/papaya"; mkdir -p "$c"; echo true >"$c/running"
	printf 'PATH=/usr/bin\nPAPAYA_TMUX=true\nPAPAYA_CHAT=1\nPAPAYA_CHAT_MACHINES=hp,mini\nTS_AUTHKEY=tskey-bootstrap\nHOME=/root\n' >"$c/env"
	printf 'volume|papaya-data|/var/lib/docker/volumes/papaya-data/_data|/var/lib/papaya|true\n' >"$c/mounts"
}
untouched() { # the old container is still papaya, running, with nothing new started
	[ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "$1: the old container is not running"
	grep -q '^docker run' "$HOME/calls" 2>/dev/null && fail "$1: a new container was started"
	grep -qE '^docker (stop|rm|rename)' "$HOME/calls" 2>/dev/null && fail "$1: the old container was touched"
	return 0
}
export FAKE_OS=Darwin FAKE_ARCH=arm64

# ---- macOS ----
newhome mac-upgrade; mkdir -p "$HOME/Library/LaunchAgents" "$HOME/.local/bin"
P="$HOME/Library/LaunchAgents/io.papaya.plist"
printf '<plist><dict><key>ProgramArguments</key><array><string>%s/.local/bin/papaya</string></array>\n<key>PAPAYA_CHAT</key><string>1</string></dict></plist>\n' "$HOME" >"$P"
cp "$P" "$W/plist.before"; echo old >"$HOME/.local/bin/papaya"
install_ok --native
cmp -s "$P" "$W/plist.before" || fail "macOS upgrade rewrote the LaunchAgent"
grep -q new-papaya "$HOME/.local/bin/papaya" || fail "macOS upgrade did not replace the binary"
grep -q "launchctl load" "$HOME/calls" || fail "macOS upgrade did not restart the service"
pass "macOS upgrade keeps the LaunchAgent byte for byte, replaces the binary, restarts"

newhome mac-fresh; install_ok --native
grep -q PAPAYA_TMUX "$HOME/Library/LaunchAgents/io.papaya.plist" || fail "first install wrote no default LaunchAgent"
grep -q "Keeping your settings" "$HOME/out" && fail "first install claimed to keep settings"
pass "macOS first install writes the default LaunchAgent"

newhome mac-elsewhere; mkdir -p "$HOME/Library/LaunchAgents"
echo '<plist><string>/opt/papaya/papaya</string></plist>' >"$HOME/Library/LaunchAgents/io.papaya.plist"
install_refuses --native
grep -q "runs a papaya other than" "$HOME/out" || fail "wrong refusal for a LaunchAgent pointing elsewhere"
[ -e "$HOME/.local/bin/papaya" ] && fail "binary installed although the service runs another one"
pass "macOS refuses when the kept LaunchAgent runs a different binary"

# ---- Linux systemd ----
export FAKE_OS=Linux FAKE_ARCH=x86_64
newhome linux-upgrade; U="$HOME/.config/systemd/user/papaya.service"; mkdir -p "$(dirname "$U")"
printf '[Service]\nEnvironment=PAPAYA_CHAT=1\nExecStart=%s/.local/bin/papaya\n' "$HOME" >"$U"; cp "$U" "$W/unit.before"
install_ok --native
cmp -s "$U" "$W/unit.before" || fail "Linux upgrade rewrote the unit"
grep -q "systemctl --user restart papaya" "$HOME/calls" || fail "Linux upgrade did not restart the service"
pass "Linux upgrade keeps the systemd unit byte for byte and restarts"

newhome linux-fresh; install_ok --native
grep -q "ExecStart=$HOME/.local/bin/papaya" "$HOME/.config/systemd/user/papaya.service" || fail "Linux first install wrote no unit"
pass "Linux first install writes the default unit"

# ---- Docker ----
newhome docker-upgrade; old_container
printf 'volume|papaya-data|/x|/var/lib/papaya|true\nbind||/srv/keys|/keys|false\n' >"$HOME/docker/papaya/mounts"
install_ok
c="$HOME/docker/papaya"; E="$c/envfile"
grep -qx 'PAPAYA_CHAT=1' "$E" && grep -qx 'PAPAYA_CHAT_MACHINES=hp,mini' "$E" || fail "Docker upgrade dropped settings"
grep -q '^TS_AUTHKEY=' "$E" && fail "Docker upgrade carried the bootstrap TS_AUTHKEY"
grep -qE '^(PATH|HOME|PAPAYA_TMUX)=' "$E" && fail "Docker upgrade carried non-settings"
grep -qx 'type=volume,src=papaya-data,dst=/var/lib/papaya' "$c/mountargs" || fail "state volume not kept"
grep -qx 'type=bind,src=/srv/keys,dst=/keys,readonly' "$c/mountargs" || fail "custom read-only bind not kept"
[ "$(ls "$HOME/docker")" = papaya ] || fail "the set-aside old container was not removed"
pass "Docker upgrade carries supported settings and every mount, not TS_AUTHKEY"

newhome docker-multiline; old_container; echo 7 >"$HOME/docker/papaya/envcount"
install_refuses; grep -q "line break" "$HOME/out" || fail "wrong refusal for a multiline value"; untouched multiline
pass "Docker refuses a multiline setting and leaves the old container alone"

newhome docker-inspect-fails; old_container; touch "$HOME/fail-inspect"
install_refuses; grep -q "could not read the current papaya container" "$HOME/out" || fail "wrong refusal on inspect failure"; untouched inspect
pass "Docker refuses when the old container cannot be read"

newhome docker-ps-fails; old_container; touch "$HOME/fail-ps"
install_refuses; untouched ps
pass "Docker refuses when it cannot tell whether Papaya is installed"

newhome docker-compose; old_container; echo myproj >"$HOME/docker/papaya/labels"
install_refuses; grep -q "Docker Compose" "$HOME/out" || fail "wrong refusal for compose"; untouched compose
pass "Docker refuses a Compose-managed container"

newhome docker-ports; old_container; echo "default 1 false 0 0" >"$HOME/docker/papaya/host"
install_refuses; untouched ports
pass "Docker refuses a container with published ports"

newhome docker-no-state; old_container; printf 'bind||/srv/keys|/keys|true\n' >"$HOME/docker/papaya/mounts"
install_refuses; grep -q "lose its identity" "$HOME/out" || fail "wrong refusal for state not on a mount"; untouched nostate
pass "Docker refuses when the state is not on a mount"

newhome docker-run-fails; old_container; touch "$HOME/fail-run"
install_refuses; grep -q "previous Papaya is back" "$HOME/out" || fail "wrong message on failed replacement"
[ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "old container not restored and running"
grep -q PAPAYA_CHAT_MACHINES "$HOME/docker/papaya/env" || fail "restored container is not the old one"
[ "$(ls "$HOME/docker")" = papaya ] || fail "leftover containers after rollback"
pass "Docker brings the old container back when the new one fails"

newhome docker-fresh; install_ok
[ -s "$HOME/docker/papaya/envfile" ] && fail "first install passed settings it did not have"
grep -qx 'type=volume,src=papaya-data,dst=/var/lib/papaya' "$HOME/docker/papaya/mountargs" || fail "first install has no state volume"
pass "Docker first install starts clean with the state volume"
echo "all installer upgrade tests passed"
