#!/bin/sh
# Papaya installer.
#
#   curl -fsSL https://papaya.fullstacklabs.org/install.sh | sh
#
# On the always-on machine that runs Papaya: starts it (in Docker when Docker
# is available, otherwise as a background service), prints the Tailscale
# sign-in link, waits for you to approve it, and prints the address to open.
#
# On the other machines where your agents run, install only the agent tools
# (papaya-say, papaya-theme, papaya-status and their skills):
#
#   curl -fsSL https://papaya.fullstacklabs.org/install.sh | sh -s -- --tools --url https://papaya.<tailnet>.ts.net
#
# Options: --tools  agent tools only     --url URL  this Papaya's address
#          --native skip Docker          --version vX.Y.Z  a specific release
#
# Re-running it upgrades in place; sessions, settings and themes are kept.
set -eu

REPO=martoast/papaya
BIN_DIR=${PAPAYA_BIN_DIR:-$HOME/.local/bin}
CONF_DIR=${XDG_CONFIG_HOME:-$HOME/.config}/papaya
MODE=full NATIVE=0 URL="" TAG=""

if [ -t 1 ]; then B=$(printf '\033[1m'); D=$(printf '\033[2m'); O=$(printf '\033[38;5;209m'); G=$(printf '\033[32m'); R=$(printf '\033[0m'); else B="" D="" O="" G="" R=""; fi
step() { printf '%s›%s %s\n' "$O" "$R" "$*"; }
ok() { printf '%s✓%s %s\n' "$G" "$R" "$*"; }
note() { printf '  %s%s%s\n' "$D" "$*" "$R"; }
die() { printf '%spapaya install: %s%s\n' "$(if [ -t 2 ]; then printf '\033[31m'; fi)" "$*" "$(if [ -t 2 ]; then printf '\033[0m'; fi)" >&2; exit 1; }

while [ $# -gt 0 ]; do
	case $1 in
		--tools) MODE=tools ;;
		--native) NATIVE=1 ;;
		--url) URL=${2:?--url needs an address}; shift ;;
		--version) TAG=${2:?--version needs a tag}; shift ;;
		-h|--help)
			cat <<'USAGE'
Papaya installer
  curl -fsSL https://papaya.fullstacklabs.org/install.sh | sh                 the Papaya server
  curl -fsSL https://papaya.fullstacklabs.org/install.sh | sh -s -- --tools --url URL   agent machines
Options: --tools  --url URL  --native (skip Docker)  --version vX.Y.Z
USAGE
			exit 0 ;;
		*) die "unknown option $1 (see --help)" ;;
	esac
	shift
done

command -v curl >/dev/null 2>&1 || die "needs curl"
command -v tar >/dev/null 2>&1 || die "needs tar"

case $(uname -s) in
	Linux) OS=linux ;;
	Darwin) OS=darwin ;;
	*) die "Papaya runs on Linux and macOS; this is $(uname -s)" ;;
esac
case $(uname -m) in
	x86_64|amd64) ARCH=amd64 ;;
	arm64|aarch64) ARCH=arm64 ;;
	*) die "no Papaya build for $(uname -m)" ;;
esac

printf '\n  %sPapaya%s  %severy agent, every machine, one browser tab%s\n\n' "$B" "$R" "$D" "$R"

if [ -z "$TAG" ]; then
	TAG=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)
	[ -n "$TAG" ] || die "could not find the latest release (is GitHub reachable?)"
fi
VER=${TAG#v}
ASSET="papaya_${VER}_${OS}_${ARCH}.tar.gz"

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT INT TERM

step "Downloading Papaya $VER for $OS/$ARCH"
curl -fsSL -o "$TMP/$ASSET" "https://github.com/$REPO/releases/download/$TAG/$ASSET" || die "download failed: $ASSET"
curl -fsSL -o "$TMP/checksums.txt" "https://github.com/$REPO/releases/download/$TAG/checksums.txt" || die "download failed: checksums.txt"
WANT=$(grep " $ASSET\$" "$TMP/checksums.txt" | cut -d' ' -f1)
if command -v sha256sum >/dev/null 2>&1; then GOT=$(sha256sum "$TMP/$ASSET" | cut -d' ' -f1); else GOT=$(shasum -a 256 "$TMP/$ASSET" | cut -d' ' -f1); fi
if [ -z "$WANT" ] || [ "$WANT" != "$GOT" ]; then die "checksum mismatch for $ASSET; not installing"; fi
mkdir -p "$TMP/x" && tar -xzf "$TMP/$ASSET" -C "$TMP/x"
ok "Verified $ASSET"

# The agent tools and skills, on every machine.
mkdir -p "$BIN_DIR"
for t in papaya-say papaya-theme papaya-status; do
	if [ -f "$TMP/x/bin/$t" ]; then cp "$TMP/x/bin/$t" "$BIN_DIR/$t" && chmod 755 "$BIN_DIR/$t"; fi
done
if [ -d "$TMP/x/skills" ]; then
	mkdir -p "$HOME/.claude/skills"
	cp -R "$TMP/x/skills/." "$HOME/.claude/skills/"
fi
ok "Agent tools in $BIN_DIR, skills in ~/.claude/skills"
case ":$PATH:" in *":$BIN_DIR:"*) ;; *) note "Add $BIN_DIR to your PATH:  export PATH=\"$BIN_DIR:\$PATH\"" ;; esac

remember_url() {
	mkdir -p "$CONF_DIR" && printf '%s\n' "$1" >"$CONF_DIR/url"
}

if [ "$MODE" = tools ]; then
	if [ -n "$URL" ]; then remember_url "$URL"; ok "Tools will talk to $URL"
	else note "Tell the tools where Papaya is:  --url https://papaya.<tailnet>.ts.net  (or set PAPAYA_URL)"; fi
	printf '\n  Status on tabs, exactly: run %spapaya-status --setup%s for the Claude Code / Codex hooks.\n\n' "$B" "$R"
	exit 0
fi

# ---- the Papaya server itself ----
logs=""
if [ "$NATIVE" = 0 ] && command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
	step "Starting Papaya in Docker"
	IMG="ghcr.io/$REPO:$VER"
	docker pull -q "$IMG" >/dev/null
	# An upgrade keeps the container's own settings and its state. Everything is
	# read and checked BEFORE the old container is touched; anything this
	# installer cannot carry over exactly makes it stop instead of guessing.
	# The settings carried over are the hub's own (internal/config). TS_AUTHKEY
	# is not: an upgrade keeps its tailnet identity from the state directory.
	SETTINGS="PAPAYA_ALLOWED_HOSTS PAPAYA_ALLOWED_SSH_USERS PAPAYA_ALLOWED_TAGS PAPAYA_ALLOWED_USERS
		PAPAYA_CHAT PAPAYA_CHAT_ATTACHMENTS PAPAYA_CHAT_DELETE PAPAYA_CHAT_IDLE_CLOSE PAPAYA_CHAT_LINKED_TERMINAL
		PAPAYA_CHAT_MACHINES PAPAYA_CHAT_PILOT PAPAYA_DETACHED_TTL PAPAYA_EPHEMERAL PAPAYA_HOSTNAME PAPAYA_HOSTS
		PAPAYA_INSECURE_SKIP_HOST_KEY PAPAYA_KEY_PATH PAPAYA_KNOWN_HOSTS PAPAYA_MAX_AUDIO_MB PAPAYA_MAX_SESSIONS
		PAPAYA_MAX_UPLOAD_MB PAPAYA_MCP_TOKEN PAPAYA_OPENAI_API_KEY PAPAYA_OPENAI_BASE_URL PAPAYA_RUNNER_BIN_DIR
		PAPAYA_RUN_TOKEN PAPAYA_SSH_USER PAPAYA_STATE_DIR PAPAYA_TLS PAPAYA_TLS_CERT PAPAYA_TLS_KEY
		PAPAYA_TRANSCRIBE_KEYWORDS PAPAYA_TRANSCRIBE_LANGUAGES PAPAYA_TRANSCRIBE_MODEL PAPAYA_UPLOAD_DIR
		PAPAYA_USE_TAILSCALE_SSH"
	KEEP="$TMP/env"
	: >"$KEEP"
	names=$(docker ps -a --format '{{.Names}}') || die "could not ask Docker whether Papaya is already installed"
	HAD=0
	if printf '%s\n' "$names" | grep -qx papaya; then
		HAD=1
		ins() { docker inspect -f "$1" papaya || die "could not read the current papaya container"; }
		proj=$(ins '{{index .Config.Labels "com.docker.compose.project"}}') || exit 1
		case $proj in "" | "<no value>") ;; *) die "papaya is run by Docker Compose (project $proj): upgrade it there (docker compose pull && docker compose up -d)" ;; esac
		host=$(ins '{{.HostConfig.NetworkMode}} {{len .HostConfig.PortBindings}} {{.HostConfig.Privileged}} {{len .HostConfig.CapAdd}} {{len .HostConfig.Devices}}') || exit 1
		case $host in "default 0 false 0 0" | "bridge 0 false 0 0") ;;
			*) die "the current papaya container has its own network, ports, privileges or devices ($host); upgrade it the way it was set up" ;; esac
		# Settings: one line per entry, so a value with a newline cannot be carried; stop.
		ins '{{range .Config.Env}}{{println .}}{{end}}' >"$TMP/env.all"
		[ "$(grep -c '' "$TMP/env.all")" = "$(ins '{{len .Config.Env}}')" ] ||
			die "a setting of the current papaya container has a line break in it; this installer cannot carry it over"
		awk -v keep="$SETTINGS" 'BEGIN { n = split(keep, k, /[ \t\n]+/); for (i = 1; i <= n; i++) ok[k[i]] = 1 }
			{ name = $0; sub(/=.*/, "", name); if (name in ok) print }' "$TMP/env.all" >"$KEEP"
		STATE=$(sed -n 's/^PAPAYA_STATE_DIR=//p' "$KEEP" | tail -1)
		STATE=${STATE:-/var/lib/papaya}
		# Storage: every mount comes back exactly as it was.
		ins '{{range .Mounts}}{{.Type}}|{{.Name}}|{{.Source}}|{{.Destination}}|{{.RW}}{{println}}{{end}}' >"$TMP/mounts"
		[ "$(grep -c '' "$TMP/mounts")" = "$(ins '{{len .Mounts}}')" ] || die "could not read the current container's storage"
		set --
		has_state=0
		while IFS='|' read -r mtype mname msrc mdst mrw extra; do
			[ -z "$extra" ] || die "a storage path of the current container has a | in it; upgrade it by hand"
			case "$mname$msrc$mdst" in *,*) die "a storage path of the current container has a comma in it; upgrade it by hand" ;; esac
			case $mtype in
				volume) m="type=volume,src=$mname,dst=$mdst" ;;
				bind) m="type=bind,src=$msrc,dst=$mdst" ;;
				*) die "the current container uses $mtype storage at $mdst; upgrade it by hand" ;;
			esac
			[ "$mrw" = true ] || m="$m,readonly"
			set -- "$@" --mount "$m"
			[ "$mdst" = "$STATE" ] && has_state=1
		done <"$TMP/mounts"
		[ "$has_state" = 1 ] || die "the current container keeps its state ($STATE) inside itself, not on a volume: an upgrade would lose its identity"
		[ -s "$KEEP" ] && ok "Keeping $(grep -c '' "$KEEP") setting(s) and $# storage mount(s) from the current container"
	else
		set -- --mount type=volume,src=papaya-data,dst=/var/lib/papaya
	fi
	# Replace: the old container is stopped and set aside, never deleted, until
	# the new one runs. If the new one fails, the old one comes back.
	if [ "$HAD" = 1 ]; then
		OLD="papaya-before-upgrade-$$"
		docker stop papaya >/dev/null || die "could not stop the current papaya container"
		docker rename papaya "$OLD" || { docker start papaya >/dev/null; die "could not set the current container aside; it is running again"; }
	fi
	if docker run -d --name papaya --restart unless-stopped -e PAPAYA_TMUX=true --env-file "$KEEP" "$@" "$IMG" >/dev/null &&
		sleep 3 && [ "$(docker inspect -f '{{.State.Running}}' papaya 2>/dev/null)" = true ]; then
		if [ "$HAD" = 1 ]; then docker rm "$OLD" >/dev/null || note "The old container is still there as $OLD; remove it with: docker rm $OLD"; fi
	else
		docker rm -f papaya >/dev/null 2>&1 || true
		if [ "$HAD" = 1 ]; then
			docker rename "$OLD" papaya && docker start papaya >/dev/null &&
				die "the new version did not start; your previous Papaya is back and running"
			die "the new version did not start, and the previous container ($OLD) could not be restarted: docker rename $OLD papaya && docker start papaya"
		fi
		die "Papaya did not start in Docker: docker logs papaya"
	fi
	logs="docker logs papaya"
	ok "Running in Docker (container papaya)"
else
	step "Installing Papaya as a background service"
	# An upgrade keeps the service file byte for byte, so it must already run
	# the binary this replaces; otherwise the new version would never start.
	for svc in "$HOME/Library/LaunchAgents/io.papaya.plist" "$HOME/.config/systemd/user/papaya.service"; do
		if [ -f "$svc" ] && ! grep -qF "$BIN_DIR/papaya" "$svc"; then
			die "$svc runs a papaya other than $BIN_DIR/papaya; set PAPAYA_BIN_DIR to that folder and run this again"
		fi
	done
	cp "$TMP/x/papaya" "$BIN_DIR/papaya" && chmod 755 "$BIN_DIR/papaya"
	if [ "$OS" = darwin ]; then
		STATE="$HOME/Library/Application Support/papaya"
		LOG="$HOME/Library/Logs/papaya.log"
		PLIST="$HOME/Library/LaunchAgents/io.papaya.plist"
		mkdir -p "$STATE" "$(dirname "$PLIST")" "$(dirname "$LOG")"
		# An upgrade keeps the LaunchAgent as it is: its environment holds this
		# install's own settings (chat, machines, attachments...). Only a first
		# install writes it.
		if [ -f "$PLIST" ]; then
			ok "Keeping your settings ($PLIST)"
		else
		cat >"$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>io.papaya</string>
  <key>ProgramArguments</key><array><string>$BIN_DIR/papaya</string></array>
  <key>EnvironmentVariables</key><dict>
    <key>PAPAYA_STATE_DIR</key><string>$STATE</string>
    <key>PAPAYA_TMUX</key><string>true</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>StandardOutPath</key><string>$LOG</string>
  <key>StandardErrorPath</key><string>$LOG</string>
</dict></plist>
EOF
		fi
		: >"$LOG"
		launchctl unload "$PLIST" 2>/dev/null || true
		launchctl load "$PLIST"
		logs="cat \"$LOG\""
		ok "Running via launchd (io.papaya); logs in $LOG"
	elif command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
		UNIT="$HOME/.config/systemd/user/papaya.service"
		mkdir -p "$(dirname "$UNIT")" "$HOME/.local/share/papaya"
		# As on macOS: an upgrade keeps the unit and its Environment= settings.
		if [ -f "$UNIT" ]; then
			ok "Keeping your settings ($UNIT)"
		else
		cat >"$UNIT" <<EOF
[Unit]
Description=Papaya: every agent, every machine, one browser tab
After=network-online.target

[Service]
Environment=PAPAYA_STATE_DIR=%h/.local/share/papaya
Environment=PAPAYA_TMUX=true
ExecStart=$BIN_DIR/papaya
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
EOF
		fi
		systemctl --user daemon-reload
		systemctl --user enable papaya >/dev/null 2>&1
		systemctl --user restart papaya
		logs="journalctl --user -u papaya --no-pager -o cat --since=-10min"
		ok "Running as a systemd user service (papaya)"
		# Without lingering, a user service stops at logout.
		if command -v loginctl >/dev/null 2>&1 && ! loginctl show-user "$(id -un)" -p Linger 2>/dev/null | grep -q yes; then
			loginctl enable-linger "$(id -un)" 2>/dev/null ||
				note "To keep Papaya running after you log out:  sudo loginctl enable-linger $(id -un)"
		fi
	else
		note "No Docker and no service manager found. Start it yourself:"
		note "  PAPAYA_TMUX=true PAPAYA_STATE_DIR=~/.local/share/papaya $BIN_DIR/papaya"
		exit 0
	fi
fi

# ---- sign in, then the address ----
address() { sh -c "$logs" 2>&1 | grep -A3 'Papaya is running' | grep -o 'https\{0,1\}://[^ │]*' | tail -1; }
signin() { sh -c "$logs" 2>&1 | grep -o 'https://login.tailscale.com/a/[A-Za-z0-9]*' | tail -1; }

step "Waiting for Papaya to join your tailnet"
shown="" i=0
while [ $i -lt 600 ]; do
	a=$(address || true)
	if [ -n "$a" ]; then
		remember_url "$a"
		printf '\n  %sPapaya is ready.%s Now open it on your phone:\n\n' "$B" "$R"
		printf '    1. Install Tailscale   iPhone   %shttps://apps.apple.com/app/tailscale/id1470499037%s\n' "$O" "$R"
		printf '                           Android  %shttps://play.google.com/store/apps/details?id=com.tailscale.ipn%s\n' "$O" "$R"
		printf '    2. Sign in with the same account you just used\n'
		printf '    3. Open  %s%s%s\n\n' "$O" "$a" "$R"
		note "The setup screen there walks you through the rest. Computers you want"
		note "to reach need Tailscale too:  https://tailscale.com/download"
		note "Nothing goes through us: Papaya runs here, on your own private network."
		note "Agent tools on other machines:"
		note "  curl -fsSL https://papaya.fullstacklabs.org/install.sh | sh -s -- --tools --url $a"
		printf '\n'
		exit 0
	fi
	l=$(signin || true)
	if [ -n "$l" ] && [ "$l" != "$shown" ]; then
		shown=$l
		printf '\n  %sSign in with Tailscale%s to put Papaya on your private network:\n\n      %s%s%s\n\n' "$B" "$R" "$O" "$l" "$R"
		note "Tailscale privately connects your own devices to each other. It's free."
		note "No account yet? That link creates one (Google, Apple, GitHub or Microsoft)."
		note "Open it on any device, your phone is fine. This waits for you."
		printf '\n'
	fi
	i=$((i + 1))
	sleep 1
done
note "Still waiting after 10 minutes. Check the log:  $logs"
