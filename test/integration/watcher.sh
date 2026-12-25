#!/usr/bin/env bash
# Integration test for Tahap 3, 4, and 9: a collector and two watchers in one
# Ubuntu 24.04 container with systemd. Telegram is replaced by a local fake.
# Proves: aveska-watcher install works and is safe to repeat, heartbeats
# reach both watchers, a stopped collector raises one alert after about 3
# minutes and one recovery message, restarting a watcher raises nothing,
# tokens are stored only as hashes, an SSH login from a new address reaches
# both watchers once through the event queue, a pairing code works once, a stale
# config revision gets 409, an app is down after 3 failed checks and not 1,
# phone and VPS tokens are refused on the other side, and a revoked phone
# token is refused at once.
# Needs docker and jq. Takes about 15 minutes. Run from CI.
set -euo pipefail

cd "$(dirname "$0")/../.."
NAME=aveska-wit
WORK=$(mktemp -d)
TG_LOG=/var/log/faketelegram.jsonl
W1=http://127.0.0.1:8081
W2=http://127.0.0.1:8082

cleanup() {
	status=$?
	if [ "$status" -ne 0 ]; then
		for u in aveska aveska-watcher aveska-watcher2 faketelegram; do
			echo "--- journal $u"
			docker exec "$NAME" journalctl -u "$u" --no-pager -n 40 2>/dev/null || true
		done
		echo "--- telegram"
		docker exec "$NAME" cat "$TG_LOG" 2>/dev/null || true
	fi
	docker rm -f "$NAME" >/dev/null 2>&1 || true
	rm -rf "$WORK"
	exit "$status"
}
trap cleanup EXIT

pass() { echo "ok   - $*"; }
fail() { echo "FAIL - $*" >&2; exit 1; }
c() { docker exec "$NAME" "$@"; }
c_in() { docker exec -i "$NAME" "$@"; }

wait_systemd() {
	for _ in $(seq 60); do
		state=$(c systemctl is-system-running 2>/dev/null || true)
		case "$state" in running | degraded) return 0 ;; esac
		sleep 1
	done
	fail "systemd did not start (state: $state)"
}

# count CHAT TEXT prints how many messages to CHAT contain TEXT.
count() {
	c sh -c "test -f $TG_LOG && cat $TG_LOG || true" | jq -r --arg chat "$1" 'select(.chat == $chat) | .text' | grep -cF -- "$2" || true
}
total() { c sh -c "test -f $TG_LOG && wc -l <$TG_LOG || echo 0"; }

# wait_count CHAT TEXT N SECONDS waits until CHAT has N messages with TEXT.
wait_count() {
	for _ in $(seq "$4"); do
		[ "$(count "$1" "$2")" -ge "$3" ] && return 0
		sleep 1
	done
	fail "chat $1: no $3 message(s) with \"$2\" within $4 s"
}

# w1 and w2 run admin commands against watcher 1 and watcher 2.
w1() { c /usr/local/bin/aveska-watcher "$@" --env /etc/aveska-watcher/env; }
w2() { c env DB=/var/lib/aveska-watcher2/watcher.db LISTEN=127.0.0.1:8082 TELEGRAM_CHAT_ID=2 /usr/local/bin/aveska-watcher "$@" --env /etc/aveska-watcher/env; }

echo "# build"
for b in aveska aveska-watcher; do
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$WORK/$b" ./cmd/$b
done
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$WORK/faketelegram" ./test/integration/faketelegram
docker build -q -t aveska-it test/integration >/dev/null
ssh-keygen -q -t ed25519 -N '' -C hp-tes -f "$WORK/id"

docker run -d --name "$NAME" --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock aveska-it >/dev/null
wait_systemd
docker cp "$WORK/aveska" "$NAME:/root/aveska"
docker cp "$WORK/aveska-watcher" "$NAME:/root/aveska-watcher"
docker cp "$WORK/faketelegram" "$NAME:/usr/local/bin/faketelegram"
pass "container is up"

echo "# collector"
c /root/aveska install --key "$(cat "$WORK/id.pub")" --services ssh >/dev/null
pass "collector installed"

echo "# two watchers and a fake Telegram"
c systemd-run --unit=faketelegram --quiet /usr/local/bin/faketelegram --listen 127.0.0.1:9000 --out "$TG_LOG"
out=$(c /root/aveska-watcher install --domain watcher.test --dry-run)
grep -q '\[rencana\]' <<<"$out" || fail "install --dry-run printed no plan"
if c test -e /etc/aveska-watcher/env; then fail "install --dry-run wrote the env file"; fi
c /root/aveska-watcher install --domain watcher.test >/dev/null
c grep -qx 'PUBLIC_URL=https://watcher.test' /etc/aveska-watcher/env || fail "install did not set PUBLIC_URL"
c sed -i -e 's|^LISTEN=.*|LISTEN=127.0.0.1:8081|' -e 's|^TELEGRAM_BOT_TOKEN=.*|TELEGRAM_BOT_TOKEN=123456:fake-token|' \
	-e 's|^TELEGRAM_CHAT_ID=.*|TELEGRAM_CHAT_ID=1|' -e 's|^NET_CHECK=.*|NET_CHECK=off|' /etc/aveska-watcher/env
c sh -c 'echo TELEGRAM_API_URL=http://127.0.0.1:9000 >>/etc/aveska-watcher/env'
c systemctl restart aveska-watcher
[ "$(c stat -c '%U:%G %a' /etc/aveska-watcher/env)" = "root:root 600" ] || fail "env owner/mode after install"
out=$(c /root/aveska-watcher install --domain watcher.test)
grep -q 'Tidak ada yang berubah' <<<"$out" || fail "repeat install changed something: $out"
c grep -qx 'TELEGRAM_CHAT_ID=1' /etc/aveska-watcher/env || fail "repeat install lost a setting"
pass "watcher installed with install --domain; repeat changes nothing"
# The second watcher stands for another person's watcher: same binary, own
# database, port, and chat.
c systemd-run --unit=aveska-watcher2 --quiet -p User=aveska-watcher -p StateDirectory=aveska-watcher2 -p Restart=always -p RestartSec=1 \
	--setenv=LISTEN=127.0.0.1:8082 --setenv=DB=/var/lib/aveska-watcher2/watcher.db \
	--setenv=TELEGRAM_BOT_TOKEN=123456:fake-token --setenv=TELEGRAM_CHAT_ID=2 \
	--setenv=TELEGRAM_API_URL=http://127.0.0.1:9000 --setenv=TIMEZONE=Asia/Jakarta \
	/usr/local/bin/aveska-watcher serve
for port in 8081 8082; do
	for _ in $(seq 30); do
		c sh -c "exec 3<>/dev/tcp/127.0.0.1/$port" 2>/dev/null && break
		sleep 1
	done
done
w1 test-telegram >/dev/null
wait_count 1 "[TES]" 1 10
pass "watchers run; test message reaches Telegram"

echo "# tokens"
TOK1=$(w1 server token it-vps --name vps-uji | grep -E '^vps_')
TOK2=$(w2 server token it-vps --name vps-uji | grep -E '^vps_')
[ -n "$TOK1" ] && [ -n "$TOK2" ] && [ "$TOK1" != "$TOK2" ] || fail "tokens not issued"
[ "$(c stat -c %U /var/lib/aveska-watcher/watcher.db)" = aveska-watcher ] || fail "server token as root left the database owned by root"
echo "$TOK1" | c_in /usr/local/bin/aveska watcher add "$W1" --token-stdin --dry-run >/dev/null
c grep -q 8081 /etc/aveska/config.json && fail "watcher add --dry-run wrote the config"
echo "$TOK1" | c_in /usr/local/bin/aveska watcher add "$W1" --token-stdin >/dev/null
echo "$TOK2" | c_in /usr/local/bin/aveska watcher add "$W2" --token-stdin >/dev/null
echo "$TOK1" | c_in /usr/local/bin/aveska watcher add "$W1" --token-stdin | grep -q 'sudah terdaftar' || fail "repeat add changed something"
[ "$(c stat -c '%U:%G %a' /etc/aveska/config.json)" = "root:aveska 640" ] || fail "config owner/mode after watcher add"
for db in /var/lib/aveska-watcher /var/lib/aveska-watcher2; do
	for tok in "$TOK1" "$TOK2"; do
		if c sh -c "cat $db/watcher.db* | grep -aqF '$tok'"; then fail "plain token found in $db"; fi
	done
done
pass "tokens issued, given to the collector, and stored only as hashes"

echo "# heartbeats reach both watchers"
for w in w1 w2; do
	for _ in $(seq 90); do
		$w server list | grep -q 'heartbeat [0-9]*s lalu' && break
		sleep 1
	done
	$w server list | tee "$WORK/$w.txt"
	grep -q 'heartbeat [0-9]*s lalu' "$WORK/$w.txt" || fail "$w got no heartbeat"
done
for _ in $(seq 150); do
	[ "$(c /usr/local/bin/aveska doctor | grep -c '\[OK\] watcher http://127.0.0.1:808[12]: heartbeat terakhir diterima')" -eq 2 ] && break
	sleep 2
done
c /usr/local/bin/aveska doctor | grep watcher
[ "$(c /usr/local/bin/aveska doctor | grep -c '\[OK\] watcher http://127.0.0.1:808[12]: heartbeat terakhir diterima')" -eq 2 ] || fail "collector doctor does not see both deliveries"
w1 doctor | tee "$WORK/wdoctor.txt"
pass "two watchers receive heartbeats from the same VPS"

echo "# events reach both watchers"
# A login from an address never seen before, written to the real journal.
c logger -t sshd "Accepted publickey for deploy from 192.0.2.99 port 40000 ssh2: ED25519 SHA256:x"
for chat in 1 2; do wait_count $chat "Login SSH ke vps-uji dari IP baru" 1 150; done
c logger -t sshd "Accepted publickey for deploy from 192.0.2.99 port 40001 ssh2: ED25519 SHA256:x"
sleep 75
for chat in 1 2; do
	[ "$(count $chat 'dari IP baru')" -eq 1 ] || fail "chat $chat: known address alerted again"
done
pass "an SSH login from a new address reaches both watchers once, through the event queue"

echo "# collector stops: one alert after about 3 minutes"
c systemctl stop aveska
stopped=$(date +%s)
wait_count 1 "VPS vps-uji tidak mengirim kabar" 1 300
elapsed=$(($(date +%s) - stopped))
wait_count 2 "VPS vps-uji tidak mengirim kabar" 1 30
# The last heartbeat came up to 60 s before the stop, and the rule is
# judged every 15 s, so the alert lands 2 to 3.5 minutes after the stop.
echo "alert after ${elapsed}s"
[ "$elapsed" -ge 110 ] && [ "$elapsed" -le 270 ] || fail "alert after ${elapsed}s, want about 3 minutes"
sleep 45
for chat in 1 2; do
	[ "$(count $chat 'tidak mengirim kabar')" -eq 1 ] || fail "chat $chat: alert repeated"
done
pass "one down alert per watcher after ${elapsed}s"

echo "# collector starts: one recovery message"
c systemctl start aveska
for chat in 1 2; do wait_count $chat "VPS vps-uji mengirim kabar lagi" 1 120; done
sleep 30
for chat in 1 2; do
	[ "$(count $chat 'mengirim kabar lagi')" -eq 1 ] || fail "chat $chat: recovery repeated"
done
c cat "$TG_LOG"
pass "one recovery message per watcher"

echo "# watcher restart raises nothing"
before=$(total)
c systemctl restart aveska-watcher
pid=$(c systemctl show -p MainPID --value aveska-watcher2)
c kill -9 "$pid"
for _ in $(seq 30); do
	pid2=$(c systemctl show -p MainPID --value aveska-watcher2)
	[ "$pid2" != 0 ] && [ "$pid2" != "$pid" ] && break
	sleep 1
done
[ "$pid2" != 0 ] && [ "$pid2" != "$pid" ] || fail "watcher 2 did not come back after kill -9"
# Past the 3 minute startup grace and a few rule ticks.
sleep 230
[ "$(total)" -eq "$before" ] || fail "restart sent: $(c tail -n +$((before + 1)) "$TG_LOG")"
w1 server list | grep -q 'heartbeat [0-9]*s lalu' || fail "watcher 1 lost the server after restart"
w2 server list | grep -q 'heartbeat [0-9]*s lalu' || fail "watcher 2 lost the server after restart"
pass "restart and kill -9 of the watchers send no alert"

echo "# removing a watcher"
c /usr/local/bin/aveska watcher remove "$W2" >/dev/null
c grep -q 8082 /etc/aveska/config.json && fail "watcher still configured"
[ "$(c /usr/local/bin/aveska watcher list | wc -l)" -eq 1 ] || fail "watcher list"
if c /usr/local/bin/aveska watcher list | grep -q vps_; then fail "watcher list shows a token"; fi
pass "watcher remove and list"

echo "# phone API, URL checks, and tokens"
# api METHOD PATH TOKEN [BODY] prints the body and, on the last line, the
# HTTP status.
api() {
	local args=(-s -w '\n%{http_code}' -X "$1")
	[ -n "$3" ] && args+=(-H "Authorization: Bearer $3")
	[ $# -ge 4 ] && args+=(-H 'Content-Type: application/json' --data-raw "$4")
	c curl "${args[@]}" "$W1$2"
}
code_of() { tail -n1; }
body_of() { sed '$d'; }

PC=$(w1 pair | sed -n 's/^Kode pairing: \([0-9]\{6\}\)$/\1/p')
[ "${#PC}" -eq 6 ] || fail "pair printed no code"
PAIR_BODY="{\"v\":1,\"code\":\"$PC\",\"deviceName\":\"HP uji\"}"
r=$(api POST /v1/pair "" "$PAIR_BODY")
PHONE=$(echo "$r" | body_of | jq -r .token)
[[ "$PHONE" == dev_* ]] || fail "pair: $r"
r=$(api POST /v1/pair "" "$PAIR_BODY")
[ "$(echo "$r" | code_of)" = 401 ] || fail "pairing code worked twice: $r"
pass "pairing code works once"

CONFIG='{"v":1,"revision":0,"timezone":"Asia/Jakarta","quiet":{"enabled":false,"from":"22:00","to":"07:00","workspaceIds":[]},"limits":{"ram":90,"disk":80},
"workspaces":[{"id":"w1","name":"Uji"}],
"servers":[{"id":"it-vps","workspaceId":"w1","name":"vps-uji","mode":"ssh","host":"127.0.0.1","port":22,"user":"aveska"}],
"apps":[{"id":"hidup","workspaceId":"w1","serverId":"it-vps","collectorApp":null,"name":"app-hidup","url":"http://127.0.0.1:8081","healthPath":"/healthz"},
{"id":"mati","workspaceId":"w1","serverId":null,"collectorApp":null,"name":"app-mati","url":"http://127.0.0.1:9","healthPath":"/"}]}'
r=$(api PUT /v1/config "$PHONE" "$CONFIG")
[ "$(echo "$r" | code_of)" = 200 ] || fail "put config: $r"
saved=$(date +%s)
r=$(api PUT /v1/config "$PHONE" "$CONFIG")
[ "$(echo "$r" | code_of)" = 409 ] || fail "stale revision not refused: $r"
echo "$r" | body_of | jq -e '.revision == 1' >/dev/null || fail "409 without the latest config: $r"
pass "config saved; a stale revision gets 409 with the latest config"

wait_count 1 "[KRITIS] App app-mati tidak bisa diakses" 1 240
elapsed=$(($(date +%s) - saved))
echo "app alert after ${elapsed}s"
# Checks start within 10 s of the save and repeat every 55-65 s, so one or
# two failures happen before 100 s and the third after.
[ "$elapsed" -ge 100 ] || fail "app alert after ${elapsed}s: fired before 3 failed checks"
sleep 20
[ "$(count 1 'app-mati')" -eq 1 ] || fail "app alert repeated"
[ "$(count 1 'app-hidup')" -eq 0 ] || fail "healthy app raised an alert"
[ "$(count 2 'app-')" -eq 0 ] || fail "the other watcher got an app alert"
r=$(api GET /v1/state "$PHONE" | body_of)
echo "$r" | jq -e '(.apps[] | select(.id == "mati") | .status) == "down" and (.apps[] | select(.id == "hidup") | .status) == "ok" and (.apps[] | select(.id == "mati") | .error) == "connect"' >/dev/null || fail "state: $r"
echo "$r" | jq -e '(.servers[] | select(.id == "it-vps") | .status) != "down"' >/dev/null || fail "state server: $r"
r=$(api GET "/v1/alerts?limit=5" "$PHONE" | body_of)
jq -e '.alerts[0].rule == "app_down" and .alerts[0].target.id == "mati"' <<<"$r" >/dev/null || fail "alerts list: $r"
pass "app down after 3 failed checks (${elapsed}s), not 1"

[ "$(api GET /v1/state "$TOK1" | code_of)" = 401 ] || fail "VPS token read the phone API"
[ "$(api POST /v1/heartbeat "$PHONE" '{}' | code_of)" = 401 ] || fail "phone token accepted for a heartbeat"
out=$(w1 revoke d1)
grep -q dicabut <<<"$out" || fail "revoke: $out"
[ "$(api GET /v1/state "$PHONE" | code_of)" = 401 ] || fail "revoked phone token still works"
pass "phone and VPS tokens are refused on the other side; a revoked token at once"

[ "$(c curl -s "$W1/healthz")" = ok ] || fail "healthz"
out=$(w1 doctor)
grep -q 'konfigurasi dari aplikasi revisi 1: 1 VPS, 2 app' <<<"$out" || fail "doctor does not see the config: $out"
w1 backup /root/cadangan.db >/dev/null
[ "$(c stat -c %a /root/cadangan.db)" = 600 ] || fail "backup mode"
pass "healthz, doctor, and backup"

echo "all watcher integration checks passed"
