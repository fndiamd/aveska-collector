#!/usr/bin/env bash
# Integration test: installs the collector in an Ubuntu 24.04 container with
# systemd and sshd, then proves what a phone key can and cannot do.
# Needs docker, ssh, sftp, scp, and jq. Run from CI, not on a laptop that
# lacks docker: the installer only ever runs inside the container.
set -euo pipefail

cd "$(dirname "$0")/../.."
NAME=aveska-it
PORT=${PORT:-2222}
WORK=$(mktemp -d)
BIN=/usr/local/bin/aveska

cleanup() {
	status=$?
	if [ "$status" -ne 0 ]; then
		echo "--- journal aveska"
		docker exec "$NAME" journalctl -u aveska --no-pager -n 50 2>/dev/null || true
		echo "--- journal ssh"
		docker exec "$NAME" journalctl -u ssh --no-pager -n 30 2>/dev/null || true
		echo "--- journal auth"
		docker exec "$NAME" journalctl _COMM=sshd-session _COMM=sshd --no-pager -n 30 2>/dev/null || true
	fi
	pkill -f "ssh .*-p $PORT" 2>/dev/null || true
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
# ssh_as KEY [ssh args...] connects as aveska with one key.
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

# wait_sample AFTER waits until a snapshot newer than AFTER (unix sec) arrives.
wait_sample() {
	local after=$1 t
	for _ in $(seq 90); do
		t=$(hp snapshot 2>/dev/null | jq -r '.sampledAt // 0' 2>/dev/null || echo 0)
		if [ "${t:-0}" -gt "$after" ]; then echo "$t"; return 0; fi
		sleep 2
	done
	echo "--- last attempt" >&2
	hp -v snapshot >&2 || true
	fail "no snapshot newer than $after"
}

# fs_state prints everything install may touch, to compare before and after.
fs_state() {
	c sh -c 'getent passwd aveska; getent group aveska; for p in /usr/local/bin/aveska /etc/systemd/system/aveska.service /etc/aveska /opt/aveska /var/lib/aveska; do
		[ -e "$p" ] && find "$p" -printf "%p %m %u:%g %s\n"; done; systemctl is-enabled aveska 2>/dev/null; true' | sort
}

echo "# build"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$WORK/aveska" ./cmd/aveska
docker build -q -t aveska-it test/integration >/dev/null
ssh-keygen -q -t ed25519 -N '' -C hp-tes -f "$WORK/id"
ssh-keygen -q -t ed25519 -N '' -C hp-kedua -f "$WORK/id2"
FP2=$(ssh-keygen -l -E sha256 -f "$WORK/id2.pub" | awk '{print $2}')

docker run -d --name "$NAME" --privileged --cgroupns=private \
	--tmpfs /run --tmpfs /run/lock -p "127.0.0.1:$PORT:22" aveska-it >/dev/null
wait_systemd
docker cp "$WORK/aveska" "$NAME:/root/aveska"
pass "container Ubuntu 24.04 with systemd and sshd is up"

echo "# install"
before=$(fs_state)
c /root/aveska install --key "$(cat "$WORK/id.pub")" --dry-run >"$WORK/dry.txt"
grep -q '\[rencana\] buat user sistem aveska' "$WORK/dry.txt" || fail "dry run did not plan the user"
[ "$(fs_state)" = "$before" ] || fail "install --dry-run changed the system"
pass "install --dry-run changes nothing"

c /root/aveska install --key "$(cat "$WORK/id.pub")" --services nginx,ssh
[ "$(c stat -c '%U:%G %a' /opt/aveska /opt/aveska/.ssh /opt/aveska/.ssh/authorized_keys | sort -u)" = "root:root 644
root:root 755" ] || fail "home, .ssh, or authorized_keys owner/mode"
[ "$(c stat -c '%U:%G %a' /etc/aveska/config.json)" = "root:aveska 640" ] || fail "config owner/mode"
[ "$(c getent shadow aveska | cut -d: -f2)" = "*" ] || fail "password hash is not *"
[ "$(c getent passwd aveska | cut -d: -f6,7)" = "/opt/aveska:/bin/sh" ] || fail "home or shell"
AVESKA_UID=$(c id -u aveska)
c id -nG aveska | grep -qw systemd-journal || fail "aveska not in systemd-journal"
if c id -nG aveska | grep -qwE 'sudo|docker'; then fail "aveska in sudo or docker"; fi
pass "install sets user, owners, and modes"

echo "# query over ssh"
t1=$(wait_sample 0)
hp snapshot >"$WORK/snap.json"
jq -e '.v == 1 and (.services | map(select(.name == "nginx" and .active == true)) | length == 1)' "$WORK/snap.json" >/dev/null \
	|| fail "snapshot lacks active nginx: $(cat "$WORK/snap.json")"
hp version | jq -e '.v == 1' >/dev/null || fail "version"
hp history cpu 1h | jq -e '.metric == "cpu" and .stepSec == 60' >/dev/null || fail "history"
pass "ssh aveska@host snapshot, version, history work with the phone key"

echo "# what the key must not do"
expect_rejected() {
	local what=$1; shift
	set +e
	out=$("$@" 2>&1)
	code=$?
	set -e
	if [ "$code" -eq 0 ]; then fail "$what: exit 0, output: $out"; fi
	if echo "$out" | grep -qE 'uid=[0-9]|root:x:0'; then fail "$what: command ran: $out"; fi
	echo "$out" >"$WORK/last.txt"
}
expect_rejected "shell" hp -T
grep -q unknown_command "$WORK/last.txt" || fail "shell: no unknown_command error: $(cat "$WORK/last.txt")"
# restrict refuses the PTY; with -tt the client then gives up.
expect_rejected "pty shell" hp -tt
grep -qi 'PTY allocation request failed' "$WORK/last.txt" || fail "pty was not refused: $(cat "$WORK/last.txt")"
for cmd in 'id' 'snapshot; id' '$(id)' 'snapshot && id' '/bin/sh -c id' 'cat /etc/passwd' $'snapshot\nid' 'snapshot extra'; do
	expect_rejected "command $(printf %q "$cmd")" hp "$cmd"
done
pass "shell, pty, and injected commands get only a JSON error"

expect_rejected "sftp" sftp -i "$WORK/id" -P "$PORT" -o UserKnownHostsFile="$WORK/known_hosts" -o BatchMode=yes -o IdentitiesOnly=yes -b - aveska@127.0.0.1 <<<'get /etc/passwd'
expect_rejected "scp" scp -i "$WORK/id" -P "$PORT" -o UserKnownHostsFile="$WORK/known_hosts" -o BatchMode=yes -o IdentitiesOnly=yes aveska@127.0.0.1:/etc/passwd "$WORK/passwd"
expect_rejected "scp legacy" scp -O -i "$WORK/id" -P "$PORT" -o UserKnownHostsFile="$WORK/known_hosts" -o BatchMode=yes -o IdentitiesOnly=yes aveska@127.0.0.1:/etc/passwd "$WORK/passwd"
[ ! -s "$WORK/passwd" ] || fail "a file was copied"
pass "sftp and scp are rejected"

# Remote forwarding is refused when requested, so ssh exits.
set +e
timeout 20 ssh -i "$WORK/id" "${SSH_OPTS[@]}" -N -o ExitOnForwardFailure=yes -R 127.0.0.1:2298:127.0.0.1:22 aveska@127.0.0.1 >/dev/null 2>&1
code=$?
set -e
[ "$code" -ne 0 ] && [ "$code" -ne 124 ] || fail "remote forward was not refused (exit $code)"
# Local and dynamic forwarding open channels lazily: a request through them
# to nginx inside the container must fail. If forwarding worked, curl would
# get HTTP 200.
for mode in "-L 127.0.0.1:2299:127.0.0.1:80" "-D 127.0.0.1:2297"; do
	# shellcheck disable=SC2086
	ssh -i "$WORK/id" "${SSH_OPTS[@]}" -N $mode aveska@127.0.0.1 >/dev/null 2>&1 &
	pid=$!
	sleep 3
	if [ "${mode:0:2}" = "-L" ]; then
		http=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 http://127.0.0.1:2299/ || true)
	else
		http=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 --socks5-hostname 127.0.0.1:2297 http://127.0.0.1:80/ || true)
	fi
	kill "$pid" 2>/dev/null || true
	wait "$pid" 2>/dev/null || true
	[ "$http" = "000" ] || fail "forwarding ${mode%% *} reached nginx (HTTP $http)"
done
c sh -c 'exec 3<>/dev/tcp/127.0.0.1/80' 2>/dev/null || c bash -c 'exec 3<>/dev/tcp/127.0.0.1/80' || fail "nginx not listening, forwarding test proves nothing"
pass "port forwarding -L, -R, and -D are refused"

echo "# key commands"
expect_rejected "second key before add" ssh_as id2 snapshot
c $BIN key add "$(cat "$WORK/id2.pub")" --dry-run >/dev/null
expect_rejected "second key after dry run" ssh_as id2 snapshot
c $BIN key add "$(cat "$WORK/id2.pub")"
c $BIN key add "$(cat "$WORK/id2.pub")" | grep -q 'sudah terdaftar' || fail "duplicate key not detected"
ssh_as id2 version | jq -e '.v == 1' >/dev/null || fail "second key cannot query"
[ "$(c $BIN key list | grep -c 'hanya query')" -eq 2 ] || fail "key list"
if c $BIN key add "$(printf '%s\n%s' "$(cat "$WORK/id.pub")" "$(cat "$WORK/id2.pub")")" 2>/dev/null; then fail "key with newline accepted"; fi
if c $BIN key add "command=\"/bin/sh\" $(cat "$WORK/id.pub")" 2>/dev/null; then fail "key with options accepted"; fi
if c $BIN key add "ssh-dss AAAAB3NzaC1kc3M=" 2>/dev/null; then fail "dsa key accepted"; fi
c $BIN key remove "$FP2"
expect_rejected "second key after remove" ssh_as id2 snapshot
hp version >/dev/null || fail "first key lost after removing the second"
pass "key add, list, and remove; bad keys rejected"

echo "# doctor"
c $BIN doctor | tee "$WORK/doctor.txt"
pass "doctor passes"

echo "# log readers"
# snapshot_after T waits for a sample taken after T and prints it.
snapshot_after() { wait_sample "$1" >/dev/null; hp snapshot; }
ssh-keygen -q -t ed25519 -N '' -C deploy -f "$WORK/deploy"
ssh-keygen -q -t ed25519 -N '' -C stranger -f "$WORK/stranger"
c useradd --create-home --shell /bin/bash deploy
c install -d -m 700 -o deploy -g deploy /home/deploy/.ssh
docker cp "$WORK/deploy.pub" "$NAME:/home/deploy/.ssh/authorized_keys"
c chown deploy:deploy /home/deploy/.ssh/authorized_keys
ssh -i "$WORK/deploy" "${SSH_OPTS[@]}" deploy@127.0.0.1 true || fail "deploy cannot log in"
for _ in 1 2 3; do
	ssh -i "$WORK/stranger" "${SSH_OPTS[@]}" root@127.0.0.1 true 2>/dev/null && fail "stranger logged in as root"
done
c sh -c 'for i in 1 2 3 4 5; do curl -s -o /dev/null http://127.0.0.1/; curl -s -o /dev/null http://127.0.0.1/missing?token=x; done'
now=$(c date +%s)
snap=$(snapshot_after "$now")
echo "$snap" | jq -e '.security.lastLogin.user == "deploy" and .security.failedLogins24h >= 3' >/dev/null \
	|| fail "real sshd logins not read: $(echo "$snap" | jq -c .security)"
echo "$snap" | jq -e '.traffic.requests1h >= 10 and .traffic.status["4xx"] >= 5 and (.traffic.topPaths | map(.path) | index("/missing")) != null' >/dev/null \
	|| fail "nginx access log not read: $(echo "$snap" | jq -c .traffic)"
pass "sshd logins (success and failure) and nginx traffic are read from the real host"

# OpenSSH 9.8+ logs as sshd-session; Ubuntu 24.04 still has 9.6, so the
# identifier is written to the real journal with logger.
c logger -t sshd-session "Accepted publickey for tester from 192.0.2.77 port 4444 ssh2: ED25519 SHA256:x"
now=$(c date +%s)
snap=$(snapshot_after "$now")
echo "$snap" | jq -e '.security.lastLogin.user == "tester" and .security.lastLogin.ip == "192.0.2.77"' >/dev/null \
	|| fail "sshd-session entry not read: $(echo "$snap" | jq -c .security)"
pass "journal entries from sshd-session are read"

c install -d /var/www/portal/storage/logs /var/www/portal/storage/framework
c touch /var/www/portal/artisan /var/www/portal/storage/logs/laravel.log /var/www/portal/storage/framework/aveska-schedule
c $BIN app add portal --path /var/www/portal --type laravel
c $BIN app list | grep -q '^portal  laravel  /var/www/portal' || fail "app list"
now=$(c date +%s)
snapshot_after "$now" | jq -e '.apps[0].name == "portal" and .apps[0].errors24h == 0 and .apps[0].schedulerSeenAt != null and .apps[0].queueSeenAt == null' >/dev/null \
	|| fail "app not in snapshot: $(hp snapshot | jq -c .apps)"
c sh -c 'printf "%s\n" "[$(date "+%Y-%m-%d %H:%M:%S")] production.ERROR: Mail to budi@example.com failed {\"exception\":\"[object] (RuntimeException(code: 0): Mail to budi@example.com failed at /var/www/portal/app/Mail/Sender.php:12)\"}" >> /var/www/portal/storage/logs/laravel.log'
now=$(c date +%s)
snapshot_after "$now" | jq -e '.apps[0].errors24h == 1' >/dev/null || fail "laravel error not counted: $(hp snapshot | jq -c .apps)"
hp errors portal >"$WORK/errors.json"
jq -e '.groups | length == 1 and .[0].type == "RuntimeException" and .[0].location == "Sender" and (.[0].message | contains("[email]")) and (.[0].message | contains("@") | not)' "$WORK/errors.json" >/dev/null \
	|| fail "errors query: $(cat "$WORK/errors.json")"
c $BIN doctor | tee "$WORK/doctor2.txt"
grep -q '\[OK\] login SSH (journald) terbaca' "$WORK/doctor2.txt" || fail "doctor does not see the journal"
grep -q '\[OK\] log app terbaca' "$WORK/doctor2.txt" || fail "doctor does not see the app log"
pass "laravel errors are grouped, redacted, and served by the errors query"

echo "# package updates"
# The image has no package lists. Fetch them as root, as apt-daily does, and
# compare the collector's count, made inside its sandbox, with root's.
c apt-get update -qq
c sh -c 'echo "*** System restart required ***" >/run/reboot-required; echo linux-image-6.8.0-51-generic >/run/reboot-required.pkgs'
want=$(c sh -c 'LC_ALL=C apt-get -s dist-upgrade | grep -c "^Inst "' || true)
lists=$(c stat -c %Y /var/lib/apt/lists)
for _ in $(seq 120); do
	hp snapshot >"$WORK/pkg.json" 2>/dev/null || true
	jq -e --argjson l "$lists" '.packages.checkedAt >= $l' "$WORK/pkg.json" >/dev/null 2>&1 && break
	sleep 2
done
jq -e --argjson n "$want" --argjson l "$lists" '.packages | .manager == "apt" and .checkedAt >= $l and .listsUpdatedAt >= $l and .upgradable == $n
	and .rebootRequired and .rebootPackages == ["linux-image-6.8.0-51-generic"]' "$WORK/pkg.json" >/dev/null \
	|| fail "packages (root sees $want updates): $(jq -c .packages "$WORK/pkg.json")"
c $BIN doctor | tee "$WORK/doctor3.txt"
grep -q "\[OK\] update paket: .* $want total" "$WORK/doctor3.txt" || fail "doctor does not see the package check"
if c journalctl -u aveska --no-pager | grep -q 'package check failed'; then fail "package check failed in the sandbox"; fi
c rm /run/reboot-required /run/reboot-required.pkgs
pass "apt simulation works in the unit's sandbox and matches root ($want updates)"

echo "# restart after kill -9 and after reboot"
pid1=$(c systemctl show -p MainPID --value aveska)
c kill -9 "$pid1"
for _ in $(seq 30); do
	pid2=$(c systemctl show -p MainPID --value aveska)
	if [ "$pid2" != "0" ] && [ "$pid2" != "$pid1" ]; then break; fi
	sleep 1
done
[ "$pid2" != "0" ] && [ "$pid2" != "$pid1" ] || fail "collector did not come back after kill -9"
c systemctl is-active aveska >/dev/null || fail "collector not active after kill -9"
pass "collector restarts after kill -9 (pid $pid1 -> $pid2)"

t2=$(hp snapshot | jq -r .sampledAt)
docker restart "$NAME" >/dev/null
wait_systemd
c systemctl is-active aveska >/dev/null || fail "collector not active after reboot"
t3=$(wait_sample "$t2")
pass "collector runs again after reboot (sample $t2 -> $t3)"

echo "# resource use (container, indicative only)"
sleep 65
c $BIN doctor | grep -E 'RAM|CPU' | tee "$WORK/usage.txt"
c systemctl show aveska -p MainPID -p MemoryCurrent -p MemoryPeak -p CPUUsageNSec
c sh -c 'grep -E "VmRSS|VmHWM" /proc/$(systemctl show -p MainPID --value aveska)/status'

echo "# reinstall keeps keys and data"
keys_before=$(c md5sum /opt/aveska/.ssh/authorized_keys)
points_before=$(hp history ram 1h | jq '[.points[] | select(.avg != null)] | length')
oldest_before=$(hp history ram 1h | jq -c '[.points[] | select(.avg != null)][0]')
c /root/aveska install | tee "$WORK/re.txt"
grep -q 'Tidak ada yang berubah' "$WORK/re.txt" || fail "second install changed something"
c $BIN uninstall
if c id aveska >/dev/null 2>&1; then fail "user left after uninstall"; fi
c test -s /var/lib/aveska/metrics.db || fail "uninstall removed data"
c /root/aveska install
[ "$(c md5sum /opt/aveska/.ssh/authorized_keys)" = "$keys_before" ] || fail "reinstall changed keys"
wait_sample "$t3" >/dev/null
points_after=$(hp history ram 1h | jq '[.points[] | select(.avg != null)] | length')
oldest_after=$(hp history ram 1h | jq -c '[.points[] | select(.avg != null)][0]')
[ "$oldest_before" != "null" ] || fail "no history before reinstall"
[ "$oldest_after" = "$oldest_before" ] || fail "oldest sample changed: $oldest_before -> $oldest_after"
[ "$points_after" -ge "$points_before" ] || fail "history lost: $points_before -> $points_after"
pass "reinstall keeps keys and data (oldest point $oldest_before kept, $points_before -> $points_after points)"

echo "# uninstall --purge"
c $BIN uninstall --purge --dry-run >/dev/null
c id aveska >/dev/null || fail "uninstall --dry-run removed the user"
c $BIN uninstall --purge
leftover=$(c sh -c 'ls -d /usr/local/bin/aveska /etc/systemd/system/aveska.service /etc/aveska /opt/aveska /var/lib/aveska 2>/dev/null; getent passwd aveska; getent group aveska; pgrep -u '"$AVESKA_UID"' 2>/dev/null; systemctl list-unit-files aveska.service --no-legend 2>/dev/null; true')
[ -z "$leftover" ] || fail "uninstall --purge left: $leftover"
c /root/aveska uninstall --purge >/dev/null || fail "second uninstall failed"
expect_rejected "key after purge" hp snapshot
pass "uninstall --purge removes everything and is safe to repeat"

echo "all integration checks passed"
