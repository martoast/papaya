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
case \$url in */healthz)
	id=\$(cat "\$HOME/docker/papaya/id" 2>/dev/null) || exit 7
	[ "\$(cat "\$HOME/docker/papaya/running")" = true ] || exit 7
	while read -r p; do case \$id in \$p)
		case \$id in new*) [ -f "\$HOME/crash-after-probe" ] && echo false >"\$HOME/docker/papaya/running" ;; esac
		exit 0 ;; esac; done <"\$HOME/healthz" 2>/dev/null; exit 7 ;;
esac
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
echo "systemctl $*" >>"$HOME/calls"
case "$*" in
*"show -p LoadState"*) { [ -f "$HOME/.config/systemd/user/papaya.service" ] || [ -f "$HOME/fragment" ]; } && echo loaded || echo not-found ;;
*"show -p FragmentPath"*) if [ -f "$HOME/fragment" ]; then cat "$HOME/fragment"; elif [ -f "$HOME/.config/systemd/user/papaya.service" ]; then echo "$HOME/.config/systemd/user/papaya.service"; fi ;;
*daemon-reload*) [ -f "$HOME/fail-reload" ] && exit 1 ;;
*"show -p ExecStart"*)
	u="$HOME/.config/systemd/user/papaya.service"; o="$HOME/.config/systemd/user/papaya.service.d/override.conf"
	f=$u; [ -f "$o" ] && f=$o
	sed -n 's/^ExecStart=\(.*\)/{ path=\1 ; argv[]=\1 ; }/p' "$f" | tail -1 ;;
esac
exit 0
EOF
cat >"$W/bin/journalctl" <<'EOF'
#!/bin/sh
printf 'Papaya is running\n\n    http://papaya.test.ts.net\n'
EOF
cat >"$W/bin/loginctl" <<'EOF'
#!/bin/sh
echo Linger=yes
EOF
cat >"$W/bin/cp" <<'EOF'
#!/bin/sh
if [ -n "${FAIL_STAGE:-}" ]; then for a; do case $a in *.papaya.new.*) exit 1 ;; esac; done; fi
exec /bin/cp "$@"
EOF
cat >"$W/bin/sleep" <<'EOF'
#!/bin/sh
exit 0
EOF
# docker: containers live in $HOME/docker/<name>/ (id, env, mounts, labels, shape, cmd, running, logs...).
cat >"$W/bin/docker" <<'EOF'
#!/bin/sh
D="$HOME/docker"; mkdir -p "$D"
echo "docker $*" >>"$HOME/calls"
# ctrlc: an interrupt now. Signals the installer itself: the outermost ancestor running install.sh
# (a $(...) subshell may sit in between). Once only.
ctrlc() {
	[ -f "$HOME/interrupted" ] && return 0; : >"$HOME/interrupted"
	p=$PPID
	while [ "$p" -gt 1 ] && ! tr '\0' ' ' </proc/$p/cmdline | grep -q 'install\.sh'; do p=$(awk '{print $4}' /proc/$p/stat); done
	q=$(awk '{print $4}' /proc/$p/stat)
	while [ "$q" -gt 1 ] && tr '\0' ' ' </proc/$q/cmdline | grep -q 'install\.sh'; do p=$q; q=$(awk '{print $4}' /proc/$q/stat); done
	kill -TERM "$p"
}
dir() { for c in "$D"/*; do [ -d "$c" ] || continue; if [ "$(basename "$c")" = "$1" ] || [ "$(cat "$c/id" 2>/dev/null)" = "$1" ]; then echo "$c"; return; fi; done; return 1; }
case $1 in
	info | pull) exit 0 ;;
	ps) [ -f "$HOME/fail-ps" ] && exit 1
		case "$*" in *"label=io.papaya.install="*)
			[ -f "$HOME/fail-ps-label" ] && exit 1
			want=""; for a; do case $a in label=io.papaya.install=*) want=${a#label=io.papaya.install=} ;; esac; done
			for c in "$D"/*; do [ -f "$c/runlabel" ] && [ "$(cat "$c/runlabel")" = "$want" ] && cat "$c/id"; done; exit 0 ;;
		esac
		ls "$D" ;;
	image) case "$*" in *Entrypoint*) cat "$HOME/image-cmd" 2>/dev/null || echo '["/usr/local/bin/papaya"]|null|papaya' ;; esac ;;
	inspect)
		[ -f "$HOME/fail-inspect" ] && { echo "inspect broke" >&2; exit 1; }
		[ $# = 2 ] && { dir "$2" >/dev/null; exit; }
		t=$3; c=$(dir "$4") || exit 1
		case $t in
			*"HostConfig.Binds"*) cat "$c/binds" 2>/dev/null || true ;;
			*"HostConfig.Mounts"*) cat "$c/hcmounts" 2>/dev/null || true ;;
			"{{.Name}}") echo "/$(basename "$c")" ;;
			*StartedAt*) echo 2026-12-07T00:00:00Z ;;
			"{{.RestartCount}}") cat "$c/restarts" 2>/dev/null || echo 0 ;;
			*compose.project*) cat "$c/labels" 2>/dev/null || echo "<no value>" ;;
			*SecurityOpt*) cat "$c/shape" 2>/dev/null || echo "bridge|{}|false|null|null|[]|null|null|false|null|||0|0|unless-stopped" ;;
			*"json .Config.Entrypoint"*) cat "$c/cmd" 2>/dev/null || echo '["/usr/local/bin/papaya"]|null|papaya' ;;
			"{{.Image}}") echo sha256:oldimage ;;
			"{{.Id}}") cat "$c/id" ;;
			*"$e := .Config.Env"*) cat "$c/env" ;;
			*"len .Config.Env"*) cat "$c/envcount" 2>/dev/null || grep -c '' "$c/env" ;;
			*"$m := .Mounts"*) cat "$c/mounts" ;;
			*"len .Mounts"*) grep -c '' "$c/mounts" || true ;;
			*RestartCount*) echo "$(cat "$c/running") $(cat "$c/restarts" 2>/dev/null || echo 0)" ;;
		esac ;;
	stop) c=$(dir "$2") && echo false >"$c/running" ;;
	start) c=$(dir "$2") && echo true >"$c/running" && rm -f "$c/restarts" ;; # a manual start resets RestartCount, as Docker does
	rename) c=$(dir "$2") || exit 1; [ -e "$D/$3" ] && { echo "name $3 is already in use" >&2; exit 1; }; mv "$c" "$D/$3"; [ -f "$HOME/interrupt-on-rename" ] && ctrlc; exit 0 ;;
	rm) shift; [ "$1" = -f ] && shift; [ -f "$HOME/fail-rm" ] && exit 1; c=$(dir "$1") && rm -rf "$c"; exit 0 ;;
	logs) shift; [ "$1" = --since ] && shift 2; c=$(dir "$1") || exit 1; [ "$(cat "$c/running")" = true ] && cat "$c/logs" 2>/dev/null; exit 0 ;;
	run)
		case "$*" in
			*" --rm "*czf*) [ -f "$HOME/fail-backup" ] && exit 1
				for a; do case $a in *:/b) bk=${a%:/b} ;; /b/*) f=${a#/b/} ;; esac; done; echo backup >"$bk/$f"; echo "backup $f" >>"$HOME/state-ops"
				[ -f "$HOME/interrupt-on-backup" ] && ctrlc; exit 0 ;;
			*" --rm "*"tar xzf"*) echo restore >>"$HOME/state-ops"; exit 0 ;;
		esac
		c="$D/papaya"; mkdir -p "$c"; id="new$$"; echo "$id" >"$c/id"; echo "$*" >"$c/args"; : >"$c/env"; : >"$c/mounts"
		while [ $# -gt 0 ]; do
			case $1 in --env-file) cp "$2" "$c/envfile" ;; --mount) echo "$2" >>"$c/mountargs" ;; --label) echo "${2#io.papaya.install=}" >"$c/runlabel" ;; esac; shift
		done
		if [ -f "$HOME/fail-run" ]; then rm -rf "$c"; exit 125; fi
		# someone else's container takes the name the moment the run fails
		if [ -f "$HOME/intruder" ]; then rm -rf "$c"; mkdir -p "$c"; echo intruder >"$c/id"; echo true >"$c/running"; exit 125; fi
		[ -f "$HOME/restart-new" ] && echo 1 >"$c/restarts"
		echo true >"$c/running"
		[ -f "$HOME/interrupt-on-run" ] && ctrlc
		if [ -f "$HOME/signin-only" ]; then printf 'To authenticate, visit:\n\n\thttps://login.tailscale.com/a/abc123\n' >"$c/logs"
		elif [ -f "$HOME/never-ready" ]; then : >"$c/logs"
		elif [ -f "$HOME/new-address" ]; then printf 'Papaya is running\n\n    %s\n' "$(cat "$HOME/new-address")" >"$c/logs"
		else printf 'Papaya is running\n\n    http://papaya.test.ts.net\n' >"$c/logs"; fi
		echo "$id" ;;
esac
EOF
cat >"$W/bin/plutil" <<'EOF'
#!/bin/sh
# plutil -extract <key> raw -o - <file>: the test plists carry "key=value" lines
key=$2; for f; do :; done
v=$(sed -n "s/^$key=//p" "$f" | head -1); [ -n "$v" ] || exit 1; echo "$v"
EOF
chmod 755 "$W/bin/"*
export PATH="$W/bin:$PATH"

newhome() { export HOME="$W/$1"; mkdir -p "$HOME"; }
install_ok() { sh "$SRC/site/install.sh" --version v9.9.9 "$@" >"$HOME/out" 2>&1 || fail "installer exited non-zero"; }
install_refuses() { if sh "$SRC/site/install.sh" --version v9.9.9 "$@" >"$HOME/out" 2>&1; then fail "installer should have refused"; fi; }
# An existing container named papaya, as the installer makes it.
old_container() {
	c="$HOME/docker/papaya"; mkdir -p "$c"; echo true >"$c/running"; echo oldid >"$c/id"
	printf 'Papaya is running\n\n    http://papaya.test.ts.net\n' >"$c/logs"
	printf 'PATH=/usr/bin\nPAPAYA_TMUX=true\nPAPAYA_CHAT=1\nPAPAYA_CHAT_MACHINES=hp,mini\nTS_AUTHKEY=tskey-bootstrap\nHOME=/root\n' >"$c/env"
	printf 'volume|papaya-data|/var/lib/docker/volumes/papaya-data/_data|/var/lib/papaya|true||local\n' >"$c/mounts"
}
untouched() { # the old container is still papaya, running, with nothing new started
	[ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "$1: the old container is not running"
	[ "$(cat "$HOME/docker/papaya/id")" = oldid ] || fail "$1: papaya is not the old container"
	grep -q '^docker run' "$HOME/calls" 2>/dev/null && fail "$1: a new container was started"
	grep -qE '^docker (stop|rm|rename)' "$HOME/calls" 2>/dev/null && fail "$1: the old container was touched"
	return 0
}
export FAKE_OS=Darwin FAKE_ARCH=arm64

# ---- macOS ----
newhome mac-upgrade; mkdir -p "$HOME/Library/LaunchAgents" "$HOME/.local/bin"
P="$HOME/Library/LaunchAgents/io.papaya.plist"
printf 'ProgramArguments.0=%s/.local/bin/papaya\nPAPAYA_CHAT=1\n' "$HOME" >"$P"
cp "$P" "$W/plist.before"; echo old >"$HOME/.local/bin/papaya"
install_ok --native
cmp -s "$P" "$W/plist.before" || fail "macOS upgrade rewrote the LaunchAgent"
grep -q new-papaya "$HOME/.local/bin/papaya" || fail "macOS upgrade did not replace the binary"
grep -q old "$HOME/.local/bin/papaya.previous" || fail "macOS upgrade kept no previous binary"
grep -q "launchctl load" "$HOME/calls" || fail "macOS upgrade did not restart the service"
ls -a "$HOME/.local/bin" | grep -q '^\.papaya\.new' && fail "staged binary left behind"
pass "macOS upgrade keeps the LaunchAgent byte for byte, swaps the binary, keeps the previous one, restarts"

newhome mac-fresh; install_ok --native
grep -q PAPAYA_TMUX "$HOME/Library/LaunchAgents/io.papaya.plist" || fail "first install wrote no default LaunchAgent"
grep -q "Keeping your settings" "$HOME/out" && fail "first install claimed to keep settings"
pass "macOS first install writes the default LaunchAgent"

newhome mac-misleading; mkdir -p "$HOME/Library/LaunchAgents" "$HOME/.local/bin"; echo old >"$HOME/.local/bin/papaya"
printf '# was %s/.local/bin/papaya\nProgramArguments.0=/opt/papaya/papaya\n' "$HOME" >"$HOME/Library/LaunchAgents/io.papaya.plist"
install_refuses --native
grep -q "runs /opt/papaya/papaya" "$HOME/out" || fail "wrong refusal for a misleading LaunchAgent"
grep -q old "$HOME/.local/bin/papaya" || fail "binary replaced although the service runs another one"
pass "macOS refuses a LaunchAgent that only mentions the path but runs another binary"

newhome mac-program-key; mkdir -p "$HOME/Library/LaunchAgents" "$HOME/.local/bin"; echo old >"$HOME/.local/bin/papaya"
printf 'Program=/usr/local/bin/papaya-wrapper\nProgramArguments.0=%s/.local/bin/papaya\n' "$HOME" >"$HOME/Library/LaunchAgents/io.papaya.plist"
install_refuses --native
grep -q old "$HOME/.local/bin/papaya" || fail "binary replaced although Program points elsewhere"
pass "macOS reads Program before ProgramArguments"

newhome mac-copy-fails; mkdir -p "$HOME/Library/LaunchAgents" "$HOME/.local/bin"; echo old >"$HOME/.local/bin/papaya"
printf 'ProgramArguments.0=%s/.local/bin/papaya\n' "$HOME" >"$HOME/Library/LaunchAgents/io.papaya.plist"
FAIL_STAGE=1 install_refuses --native
grep -q "nothing was changed" "$HOME/out" || fail "wrong message on a failed copy"
grep -q old "$HOME/.local/bin/papaya" || fail "a failed copy damaged the old binary"
grep -q "launchctl" "$HOME/calls" 2>/dev/null && fail "the service was reloaded after a failed copy"
ls -a "$HOME/.local/bin" | grep -q '^\.papaya\.new' && fail "staged binary left behind after a failed copy"
pass "macOS: a failed copy leaves the old binary and the running service alone"

# ---- Linux systemd ----
export FAKE_OS=Linux FAKE_ARCH=x86_64
newhome linux-upgrade; U="$HOME/.config/systemd/user/papaya.service"; mkdir -p "$(dirname "$U")" "$HOME/.local/bin"; echo old >"$HOME/.local/bin/papaya"
printf '[Service]\nEnvironment=PAPAYA_CHAT=1\nExecStart=%s/.local/bin/papaya\n' "$HOME" >"$U"; cp "$U" "$W/unit.before"
install_ok --native
cmp -s "$U" "$W/unit.before" || fail "Linux upgrade rewrote the unit"
grep -q new-papaya "$HOME/.local/bin/papaya" || fail "Linux upgrade did not replace the binary"
grep -q "systemctl --user restart papaya" "$HOME/calls" || fail "Linux upgrade did not restart the service"
pass "Linux upgrade keeps the systemd unit byte for byte and restarts"

newhome linux-override; U="$HOME/.config/systemd/user/papaya.service"; mkdir -p "$U.d" "$HOME/.local/bin"; echo old >"$HOME/.local/bin/papaya"
printf '[Service]\nExecStart=%s/.local/bin/papaya\n' "$HOME" >"$U"
printf '[Service]\nExecStart=\nExecStart=/srv/papaya/bin/papaya\n' >"$U.d/override.conf"
install_refuses --native
grep -q "runs /srv/papaya/bin/papaya" "$HOME/out" || fail "wrong refusal for a systemd override"
grep -q old "$HOME/.local/bin/papaya" || fail "binary replaced although an override runs another one"
pass "Linux reads the effective ExecStart (an override wins) and refuses another binary"

newhome linux-fresh; install_ok --native
grep -q "ExecStart=$HOME/.local/bin/papaya" "$HOME/.config/systemd/user/papaya.service" || fail "Linux first install wrote no unit"
pass "Linux first install writes the default unit"

# ---- Docker ----
newhome docker-upgrade; old_container
printf 'volume|papaya-data|/x|/var/lib/papaya|true||local\nbind||/srv/keys|/keys|false|rprivate|\n' >"$HOME/docker/papaya/mounts"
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

newhome docker-ports; old_container; echo 'default|{"8080/tcp":[{"HostIp":"","HostPort":"8080"}]}|false|null|null|[]|null|null|false|null|||0|0|unless-stopped' >"$HOME/docker/papaya/shape"
install_refuses; untouched ports
pass "Docker refuses a container with published ports"

newhome docker-no-state; old_container; printf 'bind||/srv/keys|/keys|true||\n' >"$HOME/docker/papaya/mounts"
install_refuses; grep -q "lose its identity" "$HOME/out" || fail "wrong refusal for state not on a mount"; untouched nostate
pass "Docker refuses when the state is not on a mount"

newhome docker-run-fails; old_container; touch "$HOME/fail-run"
install_refuses; grep -q "previous Papaya and its state are back" "$HOME/out" || fail "wrong message on failed replacement"
[ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "old container not restored and running"
grep -q PAPAYA_CHAT_MACHINES "$HOME/docker/papaya/env" || fail "restored container is not the old one"
[ "$(ls "$HOME/docker")" = papaya ] || fail "leftover containers after rollback"
pass "Docker brings the old container back when the new one fails"

newhome docker-hardened; old_container; echo 'bridge|{}|false|null|["ALL"]|[]|null|["no-new-privileges"]|true|null|||0|0|unless-stopped' >"$HOME/docker/papaya/shape"
install_refuses; grep -q "set up differently" "$HOME/out" || fail "wrong refusal for a hardened container"; untouched hardened
pass "Docker refuses a hardened container (security options, dropped capabilities, read-only root) before stopping it"

newhome docker-own-command; old_container; echo '["/usr/local/bin/papaya"]|["--debug"]|papaya' >"$HOME/docker/papaya/cmd"
install_refuses; grep -q "own command" "$HOME/out" || fail "wrong refusal for a custom command"; untouched command
pass "Docker refuses a container with its own command"

newhome docker-propagation; old_container; printf 'volume|papaya-data|/x|/var/lib/papaya|true||local\nbind||/srv/share|/share|true|rshared|\n' >"$HOME/docker/papaya/mounts"
install_refuses; grep -q "rshared propagation" "$HOME/out" || fail "wrong refusal for mount propagation"; untouched propagation
pass "Docker refuses a nondefault mount propagation"

newhome docker-volume-driver; old_container; printf 'volume|papaya-data|/x|/var/lib/papaya|true||nfs\n' >"$HOME/docker/papaya/mounts"
install_refuses; untouched driver
pass "Docker refuses a non-local volume driver"

newhome docker-never-ready; old_container; touch "$HOME/never-ready"
PAPAYA_READY_SECONDS=3 install_refuses; grep -q "previous Papaya and its state are back" "$HOME/out" || fail "wrong message for an unready replacement"
[ "$(cat "$HOME/docker/papaya/id")" = oldid ] && [ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "old container not back after an unready replacement"
grep -q '^backup ' "$HOME/state-ops" && grep -q '^restore' "$HOME/state-ops" || fail "state was not backed up before and restored after"
ls "$HOME/.papaya-backups"/papaya-state-*.tgz >/dev/null 2>&1 || fail "no state backup file"
[ "$(ls "$HOME/docker")" = papaya ] || fail "leftover containers after rollback"
pass "Docker: a running but never-ready new version is rolled back, state restored from the backup"

newhome docker-other-identity; old_container; echo "http://papaya-2.test.ts.net" >"$HOME/new-address"
PAPAYA_READY_SECONDS=3 install_refuses; [ "$(cat "$HOME/docker/papaya/id")" = oldid ] || fail "a new version on another address was kept"
pass "Docker: a new version that comes back on another address (identity lost) is rolled back"

newhome docker-backup-fails; old_container; touch "$HOME/fail-backup"
install_refuses; grep -q "could not back up" "$HOME/out" || fail "wrong message when the backup fails"
[ "$(cat "$HOME/docker/papaya/running")" = true ] && [ "$(cat "$HOME/docker/papaya/id")" = oldid ] || fail "old container not running after a failed backup"
grep -q '^docker run -d' "$HOME/calls" && fail "a new version started without a backup"
pass "Docker: no backup, no upgrade; the old container runs again"

newhome docker-locked; old_container; mkdir -p "${TMPDIR:-/tmp}/papaya-install-$(id -u).lock"
install_refuses; grep -q "another Papaya install is running" "$HOME/out" || fail "wrong refusal while another install runs"; untouched locked
rmdir "${TMPDIR:-/tmp}/papaya-install-$(id -u).lock"
pass "a second installer waits its turn (lock) and touches nothing"

newhome docker-fresh; install_ok
[ -s "$HOME/docker/papaya/envfile" ] && fail "first install passed settings it did not have"
grep -qx 'type=volume,src=papaya-data,dst=/var/lib/papaya' "$HOME/docker/papaya/mountargs" || fail "first install has no state volume"
pass "Docker first install starts clean with the state volume"
newhome docker-user-override; old_container; echo '["/usr/local/bin/papaya"]|null|0:0' >"$HOME/docker/papaya/cmd"
install_refuses; grep -q "own command or user" "$HOME/out" || fail "wrong refusal for a user override"; untouched user-override
pass "Docker refuses a container run as another user than its image's, and accepts the release's own USER papaya"

newhome docker-probe-ok; old_container; printf 'oldid\nnew*\n' >"$HOME/healthz"; install_ok
[ "$(ls "$HOME/docker")" = papaya ] && grep -q '^new' "$HOME/docker/papaya/id" || fail "an upgrade that answers /healthz was not kept"
pass "Docker: reachable from here, the new version must answer /healthz, and does"

newhome docker-probe-fails; old_container; echo oldid >"$HOME/healthz"
PAPAYA_READY_SECONDS=5 install_refuses; grep -q "did not become ready" "$HOME/out" || fail "wrong message when /healthz never answers"
[ "$(cat "$HOME/docker/papaya/id")" = oldid ] && [ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "old container not back after a failed probe"
grep -q restore "$HOME/state-ops" || fail "state not restored after a failed probe"
pass "Docker: a banner without an answering /healthz is not ready; rolled back"

newhome docker-rm-fails; old_container; touch "$HOME/never-ready" "$HOME/fail-rm"
PAPAYA_READY_SECONDS=3 install_refuses; grep -q "could not prove its new container is gone" "$HOME/out" || fail "wrong message when the new container cannot be removed"
grep -q "find /s -mindepth 1 -delete" "$HOME/out" || fail "the manual recovery does not restore the state before starting the old container"
grep -q restore "$HOME/state-ops" && fail "the state was restored while the new container may still run"
pass "Docker: the state is never put back while the replacement is still there"

newhome docker-interrupted; old_container; touch "$HOME/interrupt-on-run"
install_refuses; grep -q "interrupted" "$HOME/out" || fail "no word about the interruption"
[ "$(cat "$HOME/docker/papaya/id")" = oldid ] && [ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "old container not back after an interrupt"
grep -q restore "$HOME/state-ops" || fail "state not restored after an interrupt"
[ "$(ls "$HOME/docker")" = papaya ] || fail "leftover containers after an interrupt"
pass "Docker: an interrupted upgrade puts the previous version and its state back"

newhome docker-fresh-signin; touch "$HOME/signin-only"; install_ok
grep -q 'https://login.tailscale.com/a/abc123' "$HOME/out" || fail "the sign-in link was not shown"
[ "$(cat "$HOME/docker/papaya/running" 2>/dev/null)" = true ] || fail "the first install's container was removed while it waited for sign-in"
pass "Docker first install shows the Tailscale sign-in link at once and keeps the container"
newhome docker-interrupted-after-stop; old_container; touch "$HOME/interrupt-on-backup"
install_refuses; grep -q "interrupted" "$HOME/out" || fail "no word about the interruption after stop"
[ "$(cat "$HOME/docker/papaya/id")" = oldid ] && [ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "old container not running after an interrupt after stop"
grep -q restore "$HOME/state-ops" && fail "state restored though no new version ran"
grep -q '^docker run -d' "$HOME/calls" && fail "a new version started after the interrupt"
pass "Docker: interrupted after the old container stopped: it runs again, state untouched"

newhome docker-interrupted-after-rename; old_container; touch "$HOME/interrupt-on-rename"
install_refuses; grep -q "interrupted" "$HOME/out" || fail "no word about the interruption after rename"
[ "$(ls "$HOME/docker")" = papaya ] && [ "$(cat "$HOME/docker/papaya/id")" = oldid ] && [ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "old container not back under its name after an interrupt after rename"
grep -q restore "$HOME/state-ops" && fail "state restored though no new version ran"
pass "Docker: interrupted after the old container was set aside: it gets its name back and runs"

newhome docker-old-restarts; old_container; echo 3 >"$HOME/docker/papaya/restarts"; touch "$HOME/never-ready"
PAPAYA_READY_SECONDS=3 install_refuses; grep -q "are back and running" "$HOME/out" || fail "an old container with earlier restarts was judged not back"
pass "Docker: an old container with earlier restarts comes back (a manual start resets the count)"

newhome docker-no-address; old_container; : >"$HOME/docker/papaya/logs"
install_refuses; grep -q "could not read the address" "$HOME/out" || fail "wrong refusal without the current address"; untouched no-address
pass "Docker refuses to upgrade when it cannot read the address the current version serves"

newhome docker-restart-policy; old_container; echo 'bridge|{}|false|null|null|[]|null|null|false|null|||0|0|no' >"$HOME/docker/papaya/shape"
install_refuses; grep -q "set up differently" "$HOME/out" || fail "wrong refusal for another restart policy"; untouched restart-policy
pass "Docker refuses a container with another restart policy"

newhome docker-mount-options; old_container; echo '{"Type":"volume","Source":"papaya-data","Target":"/var/lib/papaya","VolumeOptions":{"NoCopy":true}}' >"$HOME/docker/papaya/hcmounts"
install_refuses; grep -q "options this installer cannot carry over" "$HOME/out" || fail "wrong refusal for volume-nocopy"; untouched mount-options
newhome docker-bind-z; old_container; echo '/srv/keys:/keys:ro,z' >"$HOME/docker/papaya/binds"
install_refuses; grep -q "options this installer cannot carry over" "$HOME/out" || fail "wrong refusal for a :z bind"; untouched bind-z
newhome docker-plain-mounts; old_container; echo '/srv/keys:/keys:ro' >"$HOME/docker/papaya/binds"
echo '{"Type":"volume","Source":"papaya-data","Target":"/var/lib/papaya"}' >"$HOME/docker/papaya/hcmounts"; install_ok
pass "Docker refuses mount options it would drop (volume-nocopy, :z), keeps plain mounts"

newhome linux-unit-elsewhere; mkdir -p "$HOME/.local/bin"; echo old >"$HOME/.local/bin/papaya"; echo /etc/systemd/user/papaya.service >"$HOME/fragment"
install_refuses --native; grep -q "defined in /etc/systemd/user/papaya.service" "$HOME/out" || fail "a unit defined elsewhere was not refused"
[ -f "$HOME/.config/systemd/user/papaya.service" ] && fail "a shadowing unit was written"
grep -q old "$HOME/.local/bin/papaya" || fail "the binary was replaced"
pass "Linux refuses a papaya user service defined outside ~/.config/systemd/user"

newhome linux-reload-fails; U="$HOME/.config/systemd/user/papaya.service"; mkdir -p "$(dirname "$U")" "$HOME/.local/bin"; echo old >"$HOME/.local/bin/papaya"
printf '[Service]\nExecStart=%s/.local/bin/papaya\n' "$HOME" >"$U"; touch "$HOME/fail-reload"
install_refuses --native; grep -q "daemon-reload failed" "$HOME/out" || fail "a failed daemon-reload was trusted"
grep -q old "$HOME/.local/bin/papaya" || fail "the binary was replaced after a failed reload"
pass "Linux stops when systemd cannot reload, before trusting its ExecStart"
newhome docker-rm-and-query-fail; old_container; touch "$HOME/never-ready" "$HOME/fail-rm" "$HOME/fail-ps-label"
PAPAYA_READY_SECONDS=3 install_refuses; grep -q "could not prove its new container is gone" "$HOME/out" || fail "a failed query was taken for absence"
grep -q restore "$HOME/state-ops" && fail "the state was restored without proof the replacement stopped"
pass "Docker: a failed rm and a failed inventory query never count as the replacement being gone"

newhome docker-name-collision; old_container; touch "$HOME/intruder"
install_refuses; grep -q "could not get its name back" "$HOME/out" || fail "wrong message when another container took the name"
[ "$(cat "$HOME/docker/papaya/id")" = intruder ] || fail "a container this installer did not create was removed"
pass "Docker: only this run's labelled candidate is ever removed, never another container holding the name"

newhome docker-early-restart; old_container; touch "$HOME/restart-new"
PAPAYA_READY_SECONDS=3 install_refuses; grep -q "did not become ready" "$HOME/out" || fail "a candidate that had already restarted was accepted"
[ "$(cat "$HOME/docker/papaya/id")" = oldid ] || fail "old container not back after an early restart"
pass "Docker: a candidate that restarted before it was first looked at is not ready"

newhome docker-healthy-then-crash; old_container; printf 'oldid\nnew*\n' >"$HOME/healthz"; touch "$HOME/crash-after-probe"
install_refuses; grep -q "did not become ready" "$HOME/out" || fail "one healthy answer followed by a crash was accepted"
[ "$(cat "$HOME/docker/papaya/id")" = oldid ] && [ "$(cat "$HOME/docker/papaya/running")" = true ] || fail "old container not back after healthy-then-crash"
pass "Docker: one /healthz answer followed by a crash fails the settle window"
echo "all installer upgrade tests passed"
