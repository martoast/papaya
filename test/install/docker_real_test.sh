#!/bin/sh
# Real-Docker upgrade test for site/install.sh (Sol: "Docker tests were not run"). It uses throwaway images that act
# like Papaya (print the address, keep a marker in the state volume) and its own container and volume names, so it
# never touches an installed Papaya. Needs docker; run from the repo root on a Linux machine:
#   sh test/install/docker_real_test.sh
set -eu
R=$(cd "$(dirname "$0")/../.." && pwd)
W=$(mktemp -d)
C=papaya-it-$$ V=papaya-it-data-$$
export PAPAYA_CONTAINER=$C PAPAYA_VOLUME=$V PAPAYA_BACKUP_DIR="$W/backups" PAPAYA_READY_SECONDS=15 PAPAYA_SETTLE_SECONDS=3
cleanup() { docker ps -aq --filter "name=^$C" | xargs -r docker rm -f >/dev/null 2>&1 || true; docker volume rm "$V" >/dev/null 2>&1 || true
	docker rmi papaya-it:v1 papaya-it:v2 papaya-it:bad papaya-it:crash >/dev/null 2>&1 || true; rm -rf "$W"; }
trap cleanup EXIT
fail() { echo "FAIL: $*"; [ -f "$W/out" ] && sed 's/^/  | /' "$W/out"; docker ps -a --filter "name=^$C" --format '  {{.Names}} {{.Status}} {{.Image}}'; exit 1; }
pass() { echo "ok - $*"; }

# Images: the release's shape (entrypoint path, non-root USER papaya 10001 owning the state). v1 and v2 serve the
# same address; on a first start (no marker yet) they first wait for a Tailscale sign-in, as a fresh install does.
# "bad" rewrites the state (a one-way migration) and never becomes ready.
for v in v1 v2 bad crash; do
	d="$W/img-$v"; mkdir -p "$d"
	if [ $v = bad ]; then body='echo migrated-by-bad >/var/lib/papaya/marker; sleep 3600'
	elif [ $v = crash ]; then body="printf 'Papaya is running\\n\\n    http://papaya-it.test.ts.net\\n'; sleep 1; exit 1"
	else body="grep -q . /var/lib/papaya/marker 2>/dev/null || { printf 'To authenticate, visit:\\n\\n\\thttps://login.tailscale.com/a/it$v\\n'; sleep 3; echo $v >/var/lib/papaya/marker; }; echo seen-by-$v >>/var/lib/papaya/log; printf 'Papaya is running\\n\\n    http://papaya-it.test.ts.net\\n'; sleep 3600"; fi
	printf '#!/bin/sh\n%s\n' "$body" >"$d/papaya"; chmod 755 "$d/papaya"
	printf 'FROM alpine:3.20\nRUN adduser -D -u 10001 papaya && mkdir -p /var/lib/papaya && chown papaya /var/lib/papaya\nCOPY papaya /usr/local/bin/papaya\nUSER papaya\nENTRYPOINT ["/usr/local/bin/papaya"]\n' >"$d/Dockerfile"
	docker build -q -t papaya-it:$v "$d" >/dev/null
done
# The installer downloads a release first: a fake one, served by a stub curl; uname says linux/amd64.
mkdir -p "$W/rel/pkg" "$W/bin"
printf '#!/bin/sh\necho papaya\n' >"$W/rel/pkg/papaya"; chmod 755 "$W/rel/pkg/papaya"
tar -czf "$W/rel/papaya_9.9.9_linux_amd64.tar.gz" -C "$W/rel/pkg" papaya
(cd "$W/rel" && sha256sum papaya_9.9.9_linux_amd64.tar.gz >checksums.txt)
cat >"$W/bin/curl" <<EOF
#!/bin/sh
out=""; url=""
while [ \$# -gt 0 ]; do case \$1 in -o) out=\$2; shift ;; -*) ;; *) url=\$1 ;; esac; shift; done
f="$W/rel/\$(basename "\$url")"; [ -f "\$f" ] || exit 22
if [ -n "\$out" ]; then cp "\$f" "\$out"; else cat "\$f"; fi
EOF
# shellcheck disable=SC2016 # the stub's own $1
printf '#!/bin/sh\ncase $1 in -m) echo x86_64 ;; *) echo Linux ;; esac\n' >"$W/bin/uname"; chmod 755 "$W/bin/"*
inst() { PAPAYA_IMAGE=papaya-it:$1 HOME="$W/home" PATH="$W/bin:$PATH" sh "$R/site/install.sh" --version v9.9.9 >"$W/out" 2>&1; }
marker() { docker run --rm -v "$V:/s:ro" alpine:3.20 cat /s/marker; }
mkdir -p "$W/home"

inst v1 || fail "first install"
[ "$(docker inspect -f '{{.Config.Image}} {{.State.Running}}' $C)" = "papaya-it:v1 true" ] || fail "first install is not running v1"
[ "$(marker)" = v1 ] || fail "state marker after first install"
grep -q 'https://login.tailscale.com/a/itv1' "$W/out" || fail "the first install did not show the sign-in link"
pass "real Docker: first install shows the sign-in link without waiting, runs, state on its own volume"

if inst bad; then fail "an upgrade to a never-ready version succeeded"; fi
grep -q "previous Papaya and its state are back" "$W/out" || fail "unexpected message for a never-ready upgrade"
[ "$(docker inspect -f '{{.Config.Image}} {{.State.Running}}' $C)" = "papaya-it:v1 true" ] || fail "v1 is not back and running"
[ "$(marker)" = v1 ] || fail "the never-ready version's one-way change was not undone (marker: $(marker))"
ls "$W/backups"/papaya-state-*.tgz >/dev/null || fail "no state backup"
[ "$(docker ps -aq --filter "name=^$C" | wc -l)" = 1 ] || fail "leftover containers after the rollback"
[ "$(docker run --rm -v "$V:/s:ro" alpine:3.20 stat -c %u /s/marker)" = 10001 ] || fail "the restored state is not owned by papaya (10001)"
for f in "$W/backups"/papaya-state-*.tgz; do [ "$(stat -c '%u %a' "$f")" = "$(id -u) 600" ] || fail "the backup is not private to the person running the installer"; done
[ "$(stat -c %a "$W/backups")" = 700 ] || fail "the backup folder is not private"
pass "real Docker: a never-ready upgrade that rewrote the state is rolled back, state restored, v1 serving"

if inst crash; then fail "an upgrade that announced itself and then crashed succeeded"; fi
grep -q "previous Papaya and its state are back" "$W/out" || fail "unexpected message for a crashing upgrade"
[ "$(docker inspect -f '{{.Config.Image}} {{.State.Running}}' $C)" = "papaya-it:v1 true" ] || fail "v1 is not back after a crashing upgrade"
pass "real Docker: a version that prints its address and then crashes is not ready; v1 is back"

inst v2 || fail "upgrade to v2"
[ "$(docker inspect -f '{{.Config.Image}} {{.State.Running}}' $C)" = "papaya-it:v2 true" ] || fail "v2 is not running"
[ "$(marker)" = v1 ] || fail "the upgrade lost the state"
docker run --rm -v "$V:/s:ro" alpine:3.20 grep -q seen-by-v2 /s/log || fail "v2 did not open the same state"
[ "$(docker ps -aq --filter "name=^$C" | wc -l)" = 1 ] || fail "the old container was not removed after a ready upgrade"
pass "real Docker: a ready upgrade keeps the state and removes the old container"

docker rm -f $C >/dev/null
docker run -d --name $C --restart unless-stopped --security-opt no-new-privileges --cap-drop ALL --mount "type=volume,src=$V,dst=/var/lib/papaya" papaya-it:v1 >/dev/null
id=$(docker inspect -f '{{.Id}}' $C)
if inst v2; then fail "a hardened container was upgraded"; fi
grep -q "set up differently" "$W/out" || fail "unexpected refusal for a hardened container"
[ "$(docker inspect -f '{{.Id}} {{.State.Running}}' $C)" = "$id true" ] || fail "the hardened container was touched"
pass "real Docker: a hardened container is refused before it is stopped"
echo "all real-Docker installer tests passed"
