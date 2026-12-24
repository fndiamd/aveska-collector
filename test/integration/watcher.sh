#!/usr/bin/env bash
# Integration test for Tahap 3: a collector and two watchers in one Ubuntu
# 24.04 container with systemd. Telegram is replaced by a local fake.
# Proves: heartbeats reach both watchers, a stopped collector raises one
# alert after about 3 minutes and one recovery message, restarting a watcher
# raises nothing, and tokens are stored only as hashes.
# Needs docker. Takes about 12 minutes. Run from CI.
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
docker cp "$WORK/aveska-watcher" "$NAME:/usr/local/bin/aveska-watcher"
docker cp "$WORK/faketelegram" "$NAME:/usr/local/bin/faketelegram"
docker cp deploy/aveska-watcher.service "$NAME:/etc/systemd/system/aveska-watcher.service"
pass "container is up"

echo "# collector"
c /root/aveska install --key "$(cat "$WORK/id.pub")" --services ssh >/dev/null
pass "collector installed"

echo "# two watchers and a fake Telegram"
c systemd-run --unit=faketelegram --quiet /usr/local/bin/faketelegram --listen 127.0.0.1:9000 --out "$TG_LOG"
c useradd --system --home-dir /var/lib/aveska-watcher --shell /usr/sbin/nologin aveska-watcher
c mkdir -p /etc/aveska-watcher
c_in sh -c 'cat >/etc/aveska-watcher/env && chmod 600 /etc/aveska-watcher/env' <<'EOF'
LISTEN=127.0.0.1:8081
TELEGRAM_BOT_TOKEN=123456:fake-token
TELEGRAM_CHAT_ID=1
TELEGRAM_API_URL=http://127.0.0.1:9000
TIMEZONE=Asia/Jakarta
EOF
c systemctl daemon-reload
c systemctl enable --now aveska-watcher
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

echo "all watcher integration checks passed"
