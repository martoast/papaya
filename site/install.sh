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
# One installer at a time on this machine: two racing upgrades could each set
# aside or remove the other's container.
LOCK="${TMPDIR:-/tmp}/papaya-install-$(id -u).lock"
mkdir "$LOCK" 2>/dev/null || { rm -rf "$TMP"; die "another Papaya install is running here (or one was interrupted: remove $LOCK)"; }
# An interruption during a Docker upgrade puts the previous version back first
# (interrupted, below); otherwise it only cleans up. Either way it ends here.
REPLACING=0
cleanup() { rm -rf "$TMP"; rmdir "$LOCK" 2>/dev/null; }
interrupted() { trap '' INT TERM; if [ "$REPLACING" = 1 ]; then rollback "the upgrade was interrupted"; fi; exit 130; }
trap cleanup EXIT
trap interrupted INT TERM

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
	# PAPAYA_IMAGE / PAPAYA_CONTAINER / PAPAYA_VOLUME (first install): another image (a mirror, or a local
	# build for tests) and another container name; the defaults are the release.
	IMG="${PAPAYA_IMAGE:-ghcr.io/$REPO:$VER}"
	C="${PAPAYA_CONTAINER:-papaya}"
	if [ -z "${PAPAYA_IMAGE:-}" ] || ! docker image inspect "$IMG" >/dev/null 2>&1; then
		docker pull -q "$IMG" >/dev/null || die "could not download $IMG"
	fi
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
	if printf '%s\n' "$names" | grep -qx "$C"; then
		HAD=1
		ins() { docker inspect -f "$1" "$C" || die "could not read the current papaya container"; }
		OLDID=$(ins '{{.Id}}') || exit 1
		proj=$(ins '{{index .Config.Labels "com.docker.compose.project"}}') || exit 1
		case $proj in "" | "<no value>") ;; *) die "papaya is run by Docker Compose (project $proj): upgrade it there (docker compose pull && docker compose up -d)" ;; esac
		# The supported shape is the one this installer creates: default network,
		# no published ports, no extra privileges or restrictions, no devices,
		# limits or user/command changes. Anything else would silently change on
		# recreation, so it is refused before the old container is touched.
		# (json + index, not len: Docker leaves unset lists null or out entirely)
		shape=$(ins '{{.HostConfig.NetworkMode}}|{{json (index .HostConfig "PortBindings")}}|{{.HostConfig.Privileged}}|{{json (index .HostConfig "CapAdd")}}|{{json (index .HostConfig "CapDrop")}}|{{json (index .HostConfig "Devices")}}|{{json (index .HostConfig "DeviceRequests")}}|{{json (index .HostConfig "SecurityOpt")}}|{{.HostConfig.ReadonlyRootfs}}|{{json (index .HostConfig "Tmpfs")}}|{{index .HostConfig "PidMode"}}|{{index .HostConfig "UsernsMode"}}|{{.HostConfig.Memory}}|{{.HostConfig.NanoCpus}}|{{.HostConfig.RestartPolicy.Name}}') || exit 1
		shape=$(printf '%s' "$shape" | sed -e 's/null/0/g' -e 's/\[\]/0/g' -e 's/{}/0/g')
		case $shape in "default|0|false|0|0|0|0|0|false|0|||0|0|unless-stopped" | "bridge|0|false|0|0|0|0|0|false|0|||0|0|unless-stopped") ;;
			*) die "the current papaya container was set up differently from what this installer makes (network, ports, security options, capabilities, devices, read-only root, limits or restart policy: $shape); upgrade it the way it was set up" ;; esac
		# Mount options the recreation would drop (volume-nocopy, volume or bind
		# options, SELinux :z/:Z, consistency...): only plain mounts carry over.
		# shellcheck disable=SC2016 # a Go template, not shell
		ins '{{range .HostConfig.Binds}}{{.}}{{"\n"}}{{end}}' | grep -v '^$' | grep -vE '^[^:]+:[^:]+(:ro|:rw)?$' >/dev/null &&
			die "a storage mount of the current papaya container has options this installer cannot carry over; upgrade it the way it was set up"
		# shellcheck disable=SC2016 # a Go template, not shell
		ins '{{range .HostConfig.Mounts}}{{json .}}{{"\n"}}{{end}}' | grep -v '^$' |
			sed -e 's/"Type":"[^"]*"//' -e 's/"Source":"[^"]*"//' -e 's/"Target":"[^"]*"//' -e 's/"ReadOnly":true//' -e 's/"ReadOnly":false//' -e 's/,//g' | grep -vx '{}' >/dev/null &&
			die "a storage mount of the current papaya container has options this installer cannot carry over; upgrade it the way it was set up"
		# User and command: whatever the container's own image says (the release
		# runs as its non-root user papaya); an override would be lost.
		cmd=$(ins '{{json .Config.Entrypoint}}|{{json .Config.Cmd}}|{{.Config.User}}') || exit 1
		img=$(ins '{{.Image}}') || exit 1
		icmd=$(docker image inspect -f '{{json .Config.Entrypoint}}|{{json .Config.Cmd}}|{{.Config.User}}' "$img") || die "could not read the current container's image"
		[ "$cmd" = "$icmd" ] || die "the current papaya container runs its own command or user ($cmd, its image: $icmd); upgrade it the way it was set up"
		# Settings: one line per entry (newline BETWEEN entries; docker inspect adds
		# the last), so a value with a line break shows up as an extra line: stop.
		# shellcheck disable=SC2016 # a Go template, not shell
		ins '{{range $i, $e := .Config.Env}}{{if $i}}{{"\n"}}{{end}}{{$e}}{{end}}' >"$TMP/env.all"
		nenv=$(ins '{{len .Config.Env}}') || exit 1
		[ "$nenv" = 0 ] && : >"$TMP/env.all"
		[ "$(grep -c '' "$TMP/env.all")" = "$nenv" ] ||
			die "a setting of the current papaya container has a line break in it; this installer cannot carry it over"
		awk -v keep="$SETTINGS" 'BEGIN { n = split(keep, k, /[ \t\n]+/); for (i = 1; i <= n; i++) ok[k[i]] = 1 }
			{ name = $0; sub(/=.*/, "", name); if (name in ok) print }' "$TMP/env.all" >"$KEEP"
		STATE=$(sed -n 's/^PAPAYA_STATE_DIR=//p' "$KEEP" | tail -1)
		STATE=${STATE:-/var/lib/papaya}
		# Storage: every mount comes back exactly as it was; only plain local
		# volumes and private binds are supported.
		# shellcheck disable=SC2016 # a Go template, not shell
		ins '{{range $i, $m := .Mounts}}{{if $i}}{{"\n"}}{{end}}{{$m.Type}}|{{$m.Name}}|{{$m.Source}}|{{$m.Destination}}|{{$m.RW}}|{{$m.Propagation}}|{{$m.Driver}}{{end}}' >"$TMP/mounts"
		nmnt=$(ins '{{len .Mounts}}') || exit 1
		[ "$nmnt" = 0 ] && : >"$TMP/mounts"
		[ "$(grep -c '' "$TMP/mounts")" = "$nmnt" ] || die "could not read the current container's storage"
		set --
		STATESRC=""
		while IFS='|' read -r mtype mname msrc mdst mrw mprop mdrv extra; do
			[ -z "$extra" ] || die "a storage path of the current container has a | in it; upgrade it by hand"
			case "$mname$msrc$mdst" in *,*) die "a storage path of the current container has a comma in it; upgrade it by hand" ;; esac
			case $mprop in "" | rprivate) ;; *) die "the current container's storage at $mdst uses $mprop propagation; upgrade it by hand" ;; esac
			case $mtype in
				volume) [ "$mdrv" = local ] || die "the current container's volume $mname uses the $mdrv driver; upgrade it by hand"
					m="type=volume,src=$mname,dst=$mdst"; src=$mname ;;
				bind) m="type=bind,src=$msrc,dst=$mdst"; src=$msrc ;;
				*) die "the current container uses $mtype storage at $mdst; upgrade it by hand" ;;
			esac
			[ "$mrw" = true ] || m="$m,readonly"
			set -- "$@" --mount "$m"
			[ "$mdst" = "$STATE" ] && STATESRC=$src
		done <"$TMP/mounts"
		[ -n "$STATESRC" ] || die "the current container keeps its state ($STATE) inside itself, not on a volume: an upgrade would lose its identity"
		[ -s "$KEEP" ] && ok "Keeping $(grep -c '' "$KEEP") setting(s) and $# storage mount(s) from the current container"
		# The address it serves now: the new version must come back on the same one.
		OLDADDR=$(docker logs "$C" 2>&1 | grep -A3 'Papaya is running' | grep -o 'https\{0,1\}://[^ │]*' | tail -1)
		[ -n "$OLDADDR" ] || die "could not read the address the current Papaya serves (docker logs $C); without it the upgrade cannot check the new version keeps its identity, so nothing was changed"
	else
		set -- --mount "type=volume,src=${PAPAYA_VOLUME:-papaya-data},dst=/var/lib/papaya"
	fi
	# The listener lives on the tailnet, never on a container port, so the only
	# application probe is /healthz at the tailnet address, from this machine.
	# If this machine reaches the current version that way, the new one must
	# answer there too; if it cannot (not on the tailnet), the new one must stay
	# up, unrestarted, for PAPAYA_SETTLE_SECONDS after it announced itself.
	probe() { curl -fsS -o /dev/null --max-time 5 "$1/healthz" 2>/dev/null; }
	STRICT=0
	if [ "$HAD" = 1 ] && [ -n "$OLDADDR" ] && probe "$OLDADDR"; then STRICT=1; fi
	# up ID: running and never restarted. A replacement is new, and a manual
	# docker start resets the count, so zero holds for both: no baseline is
	# sampled late enough to miss an early restart.
	up() { [ "$(docker inspect -f '{{.State.Running}} {{.RestartCount}}' "$1" 2>/dev/null)" = "true 0" ]; }
	# ready ID ADDR: within PAPAYA_READY_SECONDS this start of the container (its
	# log since .State.StartedAt, never an earlier run's banner) announces ADDR
	# (and, STRICT, answers /healthz there); then it stays up for
	# PAPAYA_SETTLE_SECONDS; then a final check: still up (and answering).
	ready() {
		n=0 seen=""
		since=$(docker inspect -f '{{.State.StartedAt}}' "$1" 2>/dev/null) || return 1
		while [ "$n" -lt "${PAPAYA_READY_SECONDS:-120}" ]; do
			up "$1" || return 1
			addr=$(docker logs --since "$since" "$1" 2>&1 | grep -A3 'Papaya is running' | grep -o 'https\{0,1\}://[^ │]*' | tail -1)
			if [ -n "$addr" ]; then [ "$addr" = "$2" ] || return 1; seen=$addr; break; fi
			sleep 1; n=$((n + 1))
		done
		[ -n "$seen" ] || return 1
		if [ "$STRICT" = 1 ]; then
			until probe "$seen"; do
				up "$1" || return 1
				n=$((n + 1)); [ "$n" -lt "${PAPAYA_READY_SECONDS:-120}" ] || return 1
				sleep 1
			done
		fi
		s=0
		while [ "$s" -lt "${PAPAYA_SETTLE_SECONDS:-15}" ]; do sleep 1; up "$1" || return 1; s=$((s + 1)); done
		up "$1" || return 1
		[ "$STRICT" = 0 ] || { probe "$seen" && up "$1"; } # inspected again after the probe: no restart during it
	}
	# candidates: the containers THIS run created (by its transaction label).
	# Fails if Docker cannot be asked: absence is only ever proven by a
	# successful query, never assumed from an error.
	candidates() { docker ps -aq --no-trunc --filter "label=io.papaya.install=$TXID"; }
	# rollback WHY: put the previous version back. This run's replacement (only
	# it: never whatever else holds the name) is removed and proven gone BEFORE
	# the state is touched; the state comes back from the backup only if the
	# replacement may have opened it. Runs to the end even if interrupted again.
	rollback() {
		trap '' INT TERM
		REPLACING=0
		# shell-quoted, so a printed command works for paths with spaces
		q() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"; }
		restore="docker run --rm --user 0:0 --entrypoint sh -v $(q "$STATESRC:/s") -v $(q "$BK:/b:ro") $(q "$HELPER") -c $(q "find /s -mindepth 1 -delete && tar xzf /b/$BKF -C /s")"
		manual="docker rename $OLD $C && docker start $C"
		[ "$STARTED" = 0 ] || manual="$restore && $manual"
		if [ "$STARTED" = 1 ]; then
			if ids=$(candidates); then
				for id in $ids; do docker rm -f "$id" >/dev/null 2>&1 || true; done
			fi
			ids=$(candidates) && [ -z "$ids" ] ||
				die "$1, and this installer could not prove its new container is gone, so Papaya's state was left alone. Remove the new container (docker ps -a --filter label=io.papaya.install=$TXID), then put the state back and start the old one: $manual"
			docker run --rm --user 0:0 --entrypoint sh -v "$STATESRC:/s" -v "$BK:/b:ro" "$HELPER" -c "find /s -mindepth 1 -delete && tar xzf /b/$BKF -C /s" >/dev/null ||
				die "$1, and the state backup could not be put back. Do not start the old container before it is: $manual"
		elif [ "$BACKED" = 0 ]; then
			rm -f "$BK/$BKF"
		fi
		# By its actual name, not a flag: an interrupt can land between the rename and the flag.
		[ "$(docker inspect -f '{{.Name}}' "$OLDID" 2>/dev/null)" = "/$C" ] || docker rename "$OLDID" "$C" ||
			die "$1; the state is back, but the previous container ($OLD) could not get its name back (is another container called $C?): docker rename $OLD $C && docker start $C"
		docker start "$OLDID" >/dev/null && ready "$OLDID" "$OLDADDR" && die "$1; your previous Papaya and its state are back and running"
		die "$1; the state is back, but the previous container did not come back by itself: docker start $C (state backup: $BK/$BKF)"
	}
	# Replace. The old container is stopped and set aside (by its ID), and its
	# state is backed up, before the new version opens that state: if the new
	# one does not become ready, or the install is interrupted, the backup is put
	# back and the old container runs again. It is removed only once the new one
	# is ready. Backup and restore run as root in the image the old container
	# already runs (trusted: it is what ran here; never the candidate), because
	# the release runs as papaya, who can neither write the backup folder nor
	# restore owners. The archive is read back before anything else happens.
	NEWID="" STARTED=0 BACKED=0
	TXID="$$-$(date +%s)-$(od -An -N4 -tx4 /dev/urandom 2>/dev/null | tr -d ' ')"
	if [ "$HAD" = 1 ]; then
		HELPER=$img
		BK="${PAPAYA_BACKUP_DIR:-$HOME/.papaya-backups}"
		# Private: the archive holds the machine's tailnet identity and settings.
		if [ ! -d "$BK" ]; then (umask 077; mkdir -p "$BK") || die "could not create $BK for the state backup"; fi
		BKF="papaya-state-$(date +%Y%m%d-%H%M%S)-$$.tgz"
		OLD="$C-before-upgrade-$$"
		REPLACING=1
		docker stop "$OLDID" >/dev/null || { REPLACING=0; die "could not stop the current papaya container"; }
		docker run --rm --user 0:0 --entrypoint sh -v "$STATESRC:/s:ro" -v "$BK:/b" "$HELPER" \
			-c 'umask 077; tar czf "$1" -C /s . && tar tzf "$1" >/dev/null && chown "$2" "$1" && chmod 600 "$1"' sh "/b/$BKF" "$(id -u):$(id -g)" >/dev/null ||
			rollback "could not back up Papaya's state before the upgrade; nothing was changed"
		BACKED=1
		ok "State backed up to $BK/$BKF"
		docker rename "$OLDID" "$OLD" || rollback "could not set the current container aside; nothing was changed"
	fi
	STARTED=1
	NEWID=$(docker run -d --name "$C" --label "io.papaya.install=$TXID" --restart unless-stopped -e PAPAYA_TMUX=true --env-file "$KEEP" "$@" "$IMG" 2>/dev/null) || NEWID=""
	if [ "$HAD" = 1 ]; then
		[ -n "$NEWID" ] && ready "$NEWID" "$OLDADDR" || rollback "the new version did not become ready"
		REPLACING=0
		docker rm "$OLDID" >/dev/null || note "The old container is still there as $OLD; remove it with: docker rm $OLD"
	else
		# A first install signs in to Tailscale next, which waits for the person:
		# the sign-in link is shown below, as soon as it is printed. The container
		# is only checked to be up; it stays, whatever happens, for its log.
		[ -n "$NEWID" ] || die "Papaya did not start in Docker: docker logs $C"
		sleep 2
		up "$NEWID" || die "Papaya stopped right after starting in Docker: docker logs $C"
	fi
	logs="docker logs $C"
	ok "Running in Docker (container $C)"
else
	step "Installing Papaya as a background service"
	# An upgrade keeps the service file byte for byte, so it must already run
	# the binary this replaces: the EFFECTIVE executable of that service is read
	# (launchd: Program, else the first ProgramArguments; systemd: ExecStart
	# after overrides), never a text search of the file.
	want="$BIN_DIR/papaya"
	if [ "$OS" = darwin ] && [ -f "$HOME/Library/LaunchAgents/io.papaya.plist" ]; then
		P="$HOME/Library/LaunchAgents/io.papaya.plist"
		exe=$(plutil -extract Program raw -o - "$P" 2>/dev/null) || exe=$(plutil -extract ProgramArguments.0 raw -o - "$P" 2>/dev/null) || exe=""
		[ "$exe" = "$want" ] || die "your LaunchAgent ($P) runs ${exe:-something this installer cannot read}, not $want; set PAPAYA_BIN_DIR to that folder, or upgrade it by hand"
	elif [ "$OS" != darwin ] && command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1 &&
		{ [ -f "$HOME/.config/systemd/user/papaya.service" ] || [ "$(systemctl --user show -p LoadState --value papaya 2>/dev/null)" = loaded ]; }; then
		# The unit systemd actually uses, wherever it is defined: this installer
		# only keeps (or writes) ~/.config/systemd/user/papaya.service, which
		# would silently take over from a unit defined anywhere else.
		systemctl --user daemon-reload || die "systemctl --user daemon-reload failed; fix the papaya user service first"
		frag=$(systemctl --user show -p FragmentPath --value papaya 2>/dev/null)
		[ "$frag" = "$HOME/.config/systemd/user/papaya.service" ] ||
			die "your papaya user service is defined in ${frag:-a place this installer cannot read}, not $HOME/.config/systemd/user/papaya.service; upgrade it by hand"
		starts=$(systemctl --user show -p ExecStart --value papaya 2>/dev/null)
		exe=$(printf '%s\n' "$starts" | sed -n 's/.*path=\([^ ;]*\).*/\1/p')
		[ "$(printf '%s\n' "$exe" | grep -c .)" = 1 ] && [ "$exe" = "$want" ] ||
			die "your papaya user service runs ${exe:-something this installer cannot read}, not $want (an override?); set PAPAYA_BIN_DIR to that folder, or upgrade it by hand"
	fi
	# The new binary is staged next to the old one and swapped in one rename,
	# so an interrupted or failed copy leaves the running install as it was.
	NEWBIN="$BIN_DIR/.papaya.new.$$"
	if ! cp "$TMP/x/papaya" "$NEWBIN" 2>/dev/null || ! chmod 755 "$NEWBIN"; then
		rm -f "$NEWBIN"; die "could not write the new Papaya into $BIN_DIR; nothing was changed"
	fi
	[ -f "$want" ] && cp -p "$want" "$BIN_DIR/papaya.previous" 2>/dev/null
	mv -f "$NEWBIN" "$want" || { rm -f "$NEWBIN"; die "could not put the new Papaya in place; nothing was changed"; }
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
