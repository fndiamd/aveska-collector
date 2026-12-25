#!/usr/bin/env bash
# Integration test: updating keeps data and configuration.
#
# Collector: installs the release named by OLD (default v0.3.0, checked
# against its SHA256SUMS), lets it collect, then updates to this build the
# way docs/11-panduan-collector.md says: run install again with the new
# binary. Keys, services, history, and the database must survive, including
# the schema upgrade.
#
# Watcher: installs this build as an "old" version, issues a VPS token, then
# updates to the same code built with another version. Settings, servers,
# and the token must survive.
#
# Needs docker, ssh, curl, sha256sum, and jq. Run from CI: the installer only
# ever runs inside the container.
set -euo pipefail

cd "$(dirname "$0")/../.."
NAME=aveska-upgrade
PORT=${PORT:-2223}
OLD=${OLD:-v0.3.0}
REPO=https://github.com/fndiamd/aveska-collector
WORK=$(mktemp -d)
BIN=/usr/local/bin/aveska
NEW_VERSION=9.9.9-upgrade
PKG=github.com/fndiamd/aveska-collector/internal/buildinfo

cleanup() {
	status=$?
	if [ "$status" -ne 0 ]; then
		echo "--- journal aveska"
		docker exec "$NAME" journalctl -u aveska --no-pager -n 50 2>/dev/null || true
		echo "--- journal aveska-watcher"
		docker exec "$NAME" journalctl -u aveska-watcher --no-pager -n 50 2>/dev/null || true
	fi
	docker rm -f "$NAME" >/dev/null 2>&1 || true
	rm -rf "$WORK"
	exit "$status"
}
trap cleanup EXIT

pass() { echo "ok   - $*"; }
fail() { echo "FAIL - $*" >&2; exit 1; }
c() { docker exec "$NAME" "$@"; }

SSH_OPTS=(-p "$PORT" -o UserKnownHostsFile="$WORK/known_hosts" -o StrictHostKeyChecking=accept-new
	-o BatchMode=yes -o ConnectTimeout=10 -o IdentitiesOnly=yes -o ControlMaster=no)
ssh_as() { local key=$1; shift; ssh -i "$WORK/$key" "${SSH_OPTS[@]}" aveska@127.0.0.1 "$@"; }
hp() { ssh_as id "$@"; }

wait_systemd() {
	for _ in $(seq 60); do
		state=$(c systemctl is-system-running 2>/dev/null || true)
		case "$state" in running | degraded) return 0 ;; esac
		sleep 1
	done
	fail "systemd did not start (state: $state)"
}

wait_sample() {
	local after=$1 t
	for _ in $(seq 90); do
		t=$(hp snapshot 2>/dev/null | jq -r '.sampledAt // 0' 2>/dev/null || echo 0)
		if [ "${t:-0}" -gt "$after" ]; then echo "$t"; return 0; fi
		sleep 2
	done
	fail "no snapshot newer than $after"
}

echo "# download $OLD and build"
for f in aveska-linux-amd64 SHA256SUMS; do
	curl -fsSL --retry 3 -o "$WORK/$f" "$REPO/releases/download/$OLD/$f"
done
(cd "$WORK" && grep ' aveska-linux-amd64$' SHA256SUMS | sha256sum -c --quiet) || fail "$OLD checksum mismatch"
chmod +x "$WORK/aveska-linux-amd64"
mv "$WORK/aveska-linux-amd64" "$WORK/aveska-old"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-X $PKG.Version=$NEW_VERSION" -o "$WORK/aveska-new" ./cmd/aveska
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-X $PKG.Version=0.0.1-old" -o "$WORK/aveska-watcher-old" ./cmd/aveska-watcher
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-X $PKG.Version=$NEW_VERSION" -o "$WORK/aveska-watcher-new" ./cmd/aveska-watcher
docker build -q -t aveska-it test/integration >/dev/null
ssh-keygen -q -t ed25519 -N '' -C hp-satu -f "$WORK/id"
ssh-keygen -q -t ed25519 -N '' -C hp-dua -f "$WORK/id2"

docker run -d --name "$NAME" --privileged --cgroupns=private \
	--tmpfs /run --tmpfs /run/lock -p "127.0.0.1:$PORT:22" aveska-it >/dev/null
wait_systemd
for b in aveska-old aveska-new aveska-watcher-old aveska-watcher-new; do
	docker cp "$WORK/$b" "$NAME:/root/$b"
done
pass "container is up; $OLD verified against SHA256SUMS"

echo "# collector $OLD"
c /root/aveska-old install --key "$(cat "$WORK/id.pub")" --services nginx,ssh >/dev/null
c /root/aveska-old key add "$(cat "$WORK/id2.pub")" >/dev/null
t1=$(wait_sample 0)
old_version=$(hp version | jq -r .collector)
[ "$old_version" = "${OLD#v}" ] || fail "old collector reports $old_version, want ${OLD#v}"
# Two minutes of samples, so there is history to lose.
sleep 120
t2=$(wait_sample "$t1")
keys_before=$(c md5sum /opt/aveska/.ssh/authorized_keys)
config_before=$(c cat /etc/aveska/config.json | jq -S .)
oldest_before=$(hp history ram 1h | jq -c '[.points[] | select(.avg != null)][0]')
points_before=$(hp history ram 1h | jq '[.points[] | select(.avg != null)] | length')
[ "$oldest_before" != "null" ] && [ "$points_before" -ge 2 ] || fail "old collector stored no history"
pass "$OLD collects ($points_before points, oldest $oldest_before)"

echo "# update collector to this build"
c /root/aveska-new install | tee "$WORK/update.txt"
grep -q '\[ubah\] *systemctl restart aveska\.service' "$WORK/update.txt" || fail "update did not restart the service"
c systemctl is-active aveska >/dev/null || fail "collector not active after update"
t3=$(wait_sample "$t2")
[ "$(hp version | jq -r .collector)" = "$NEW_VERSION" ] || fail "collector still reports the old version"
[ "$(c md5sum /opt/aveska/.ssh/authorized_keys)" = "$keys_before" ] || fail "update changed authorized_keys"
ssh_as id2 version >/dev/null || fail "second key stopped working"
config_after=$(c cat /etc/aveska/config.json | jq -S .)
for k in services; do
	[ "$(jq -c ".$k" <<<"$config_before")" = "$(jq -c ".$k" <<<"$config_after")" ] || fail "config .$k changed: $config_before -> $config_after"
done
[ "$(c stat -c '%U:%G %a' /etc/aveska/config.json)" = "root:aveska 640" ] || fail "config owner/mode after update"
[ "$(c stat -c '%U %a' /var/lib/aveska/metrics.db)" = "aveska 600" ] || fail "database owner/mode after update"
oldest_after=$(hp history ram 1h | jq -c '[.points[] | select(.avg != null)][0]')
points_after=$(hp history ram 1h | jq '[.points[] | select(.avg != null)] | length')
[ "$oldest_after" = "$oldest_before" ] || fail "oldest sample changed: $oldest_before -> $oldest_after"
[ "$points_after" -ge "$points_before" ] || fail "history lost: $points_before -> $points_after"
hp snapshot | jq -e '.services | map(select(.name == "nginx")) | length == 1' >/dev/null || fail "snapshot lost nginx after update"
c grep -qx 'MemoryDenyWriteExecute=yes' /etc/systemd/system/aveska.service || fail "unit not rewritten by the update"
c $BIN doctor >"$WORK/doctor.txt" || { cat "$WORK/doctor.txt"; fail "doctor fails after update"; }
pass "update to $NEW_VERSION keeps keys, services, and history (sample $t3, $points_before -> $points_after points)"

out=$(c /root/aveska-new install)
grep -q 'Tidak ada yang berubah' <<<"$out" || fail "repeat install after update changed something: $out"
pass "install after the update changes nothing"

echo "# watcher update"
c /root/aveska-watcher-old install --domain watcher.test >/dev/null
# A line the admin added must survive the update.
c sh -c 'echo "# catatan admin: jangan dihapus" >>/etc/aveska-watcher/env'
TOK=$(c /usr/local/bin/aveska-watcher server token up-vps --name vps-update | grep -E '^vps_')
[ -n "$TOK" ] || fail "no VPS token issued"
env_before=$(c md5sum /etc/aveska-watcher/env)
# id and name only: the rest of the line shows the heartbeat age.
servers_before=$(c /usr/local/bin/aveska-watcher server list | awk '{print $1, $2}')
heartbeat() {
	local now
	now=$(date +%s)
	c curl -s -o /dev/null -w '%{http_code}' -X POST http://127.0.0.1:8080/v1/heartbeat \
		-H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
		-d "{\"v\":1,\"sampledAt\":$now,\"collector\":\"upgrade-test\",\"resources\":{\"cpu\":1,\"ram\":2,\"disk\":3}}"
}
wait_watcher() {
	for _ in $(seq 30); do
		# Any HTTP answer counts; /healthz may still be 503 right after start.
		c curl -s -o /dev/null --max-time 2 http://127.0.0.1:8080/healthz && return 0
		sleep 1
	done
	fail "watcher does not listen on 8080"
}
wait_watcher
[ "$(heartbeat)" = 204 ] || fail "old watcher rejects the heartbeat"
c /root/aveska-watcher-new install --domain watcher.test | tee "$WORK/wupdate.txt"
grep -q '\[ubah\] *systemctl restart aveska-watcher' "$WORK/wupdate.txt" || fail "watcher update did not restart the service"
wait_watcher
[ "$(c /usr/local/bin/aveska-watcher version | jq -r .watcher)" = "$NEW_VERSION" ] || fail "watcher binary not replaced"
[ "$(c md5sum /etc/aveska-watcher/env)" = "$env_before" ] || fail "watcher update changed the env file"
[ "$(c /usr/local/bin/aveska-watcher server list | awk '{print $1, $2}')" = "$servers_before" ] || fail "watcher update changed the server list"
[ "$(c stat -c '%U %a' /var/lib/aveska-watcher/watcher.db)" = "aveska-watcher 600" ] || fail "watcher database owner/mode after update"
code=$(heartbeat)
[ "$code" = 204 ] || fail "VPS token rejected after the watcher update (HTTP $code)"
pass "watcher update keeps settings, servers, and VPS tokens"

echo "all upgrade checks passed"
