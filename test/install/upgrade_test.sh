#!/bin/sh
# Upgrade test for site/install.sh: an upgrade must keep the install's own
# settings. Runs the real installer against stub curl/uname/launchctl/docker in
# a scratch HOME, so nothing on the machine running it is touched. Run it in a
# throwaway container:
#   docker run --rm -v "$PWD":/src:ro alpine:3.20 sh /src/test/install/upgrade_test.sh
set -eu
SRC=${SRC:-/src}
W=$(mktemp -d)
fail() { echo "FAIL: $*"; exit 1; }
pass() { echo "ok - $*"; }

# A fake release v9.9.9 for darwin/arm64 and linux/amd64.
mkdir -p "$W/rel/pkg"
printf '#!/bin/sh\necho new-papaya\n' >"$W/rel/pkg/papaya"; chmod 755 "$W/rel/pkg/papaya"
for a in darwin_arm64 linux_amd64; do tar -czf "$W/rel/papaya_9.9.9_$a.tar.gz" -C "$W/rel/pkg" papaya; done
(cd "$W/rel" && sha256sum papaya_9.9.9_*.tar.gz >checksums.txt)

# Stubs.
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
case $1 in -s) echo "${FAKE_OS:-Darwin}" ;; -m) echo "${FAKE_ARCH:-arm64}" ;; *) echo "${FAKE_OS:-Darwin}" ;; esac
EOF
cat >"$W/bin/launchctl" <<'EOF'
#!/bin/sh
echo "launchctl $*" >>"$HOME/calls"
if [ "$1" = load ]; then
	printf 'Papaya is running. Open it:\n\n    http://papaya.test.ts.net\n' >>"$HOME/Library/Logs/papaya.log"
fi
EOF
cat >"$W/bin/docker" <<'EOF'
#!/bin/sh
echo "docker $*" >>"$HOME/calls"
case $1 in
	info) exit 0 ;;
	pull|rm) exit 0 ;;
	inspect)
		[ -f "$HOME/container" ] || exit 1
		case "$*" in *Config.Env*) cat "$HOME/container" ;; esac ;;
	run)
		while [ $# -gt 0 ]; do [ "$1" = --env-file ] && cp "$2" "$HOME/envfile-used"; shift; done ;;
	logs) printf 'Papaya is running\n\n    http://papaya.test.ts.net\n' ;;
esac
EOF
chmod 755 "$W/bin/"*
export PATH="$W/bin:$PATH"

run_install() { sh "$SRC/site/install.sh" --version v9.9.9 "$@" >"$HOME/out" 2>&1 || { cat "$HOME/out"; fail "installer exited non-zero"; }; }

# 1) macOS upgrade: an existing LaunchAgent with chat settings is kept byte for byte.
export HOME="$W/mac-upgrade"; mkdir -p "$HOME/Library/LaunchAgents" "$HOME/.local/bin"
P="$HOME/Library/LaunchAgents/io.papaya.plist"
cat >"$P" <<'EOF'
<plist><dict><key>Label</key><string>io.papaya</string>
<key>EnvironmentVariables</key><dict><key>PAPAYA_CHAT</key><string>1</string><key>PAPAYA_CHAT_MACHINES</key><string>air</string></dict></dict></plist>
EOF
cp "$P" "$W/plist.before"
echo old >"$HOME/.local/bin/papaya"
FAKE_OS=Darwin FAKE_ARCH=arm64 run_install --native
cmp -s "$P" "$W/plist.before" || fail "macOS upgrade rewrote the LaunchAgent"
grep -q new-papaya "$HOME/.local/bin/papaya" || fail "macOS upgrade did not replace the binary"
grep -q "launchctl load" "$HOME/calls" || fail "macOS upgrade did not restart the service"
grep -q "Keeping your settings" "$HOME/out" || fail "macOS upgrade did not say it kept the settings"
pass "macOS upgrade keeps the LaunchAgent, replaces the binary, restarts"

# 2) macOS first install: the LaunchAgent is written with the defaults.
export HOME="$W/mac-fresh"; mkdir -p "$HOME"
FAKE_OS=Darwin FAKE_ARCH=arm64 run_install --native
P="$HOME/Library/LaunchAgents/io.papaya.plist"
[ -f "$P" ] || fail "first install wrote no LaunchAgent"
grep -q PAPAYA_TMUX "$P" || fail "first install LaunchAgent lacks PAPAYA_TMUX"
grep -q "Keeping your settings" "$HOME/out" && fail "first install claimed to keep settings"
pass "macOS first install writes the default LaunchAgent"

# 3) Docker upgrade: the old container's PAPAYA_*/TS_* values reach the new one.
export HOME="$W/docker-upgrade"; mkdir -p "$HOME"
printf 'PATH=/usr/bin\nPAPAYA_TMUX=true\nPAPAYA_CHAT=1\nPAPAYA_CHAT_MACHINES=hp,mini\nTS_AUTHKEY=tskey-test\nHOME=/root\n' >"$HOME/container"
FAKE_OS=Linux FAKE_ARCH=x86_64 run_install
E="$HOME/envfile-used"
[ -f "$E" ] || fail "docker run got no --env-file"
grep -qx 'PAPAYA_CHAT=1' "$E" && grep -qx 'PAPAYA_CHAT_MACHINES=hp,mini' "$E" && grep -qx 'TS_AUTHKEY=tskey-test' "$E" || { cat "$E"; fail "docker upgrade dropped settings"; }
grep -q '^PATH=' "$E" && fail "docker upgrade copied PATH"
grep -q '^PAPAYA_TMUX=' "$E" && fail "docker upgrade duplicated PAPAYA_TMUX"
pass "Docker upgrade carries PAPAYA_*/TS_* settings, nothing else"

# 4) Docker first install: an empty env file, no error.
export HOME="$W/docker-fresh"; mkdir -p "$HOME"
FAKE_OS=Linux FAKE_ARCH=x86_64 run_install
[ ! -s "$HOME/envfile-used" ] || fail "docker first install passed settings it did not have"
pass "Docker first install starts clean"
echo "all installer upgrade tests passed"
