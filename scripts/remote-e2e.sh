#!/usr/bin/env bash
# Two-host end-to-end check against a real remote machine.
#
#   part A: the full black-box e2e suite (e2e/), compiled here for linux/amd64
#           and executed on the remote host
#   part B: a remote node and a local node peered over the public internet,
#           plus checks of the API's security defaults, P2P hardening, sync,
#           relay, SSE, signed webhooks, stratum, metrics and reconnection
#
# Usage:
#   scripts/remote-e2e.sh <ssh-host> [label]
#
#   <ssh-host>  anything ssh accepts (user@host, an ~/.ssh/config alias). The
#               remote needs: linux/amd64, curl, python3, nc, and the P2P port
#               ($P2P, default 29100) reachable from here — open it in the
#               remote's firewall if it has one (`ufw allow 29100/tcp`); part B
#               stops with that hint when it is not. Everything is put under
#               ~/dnas-e2e on the remote and removed on exit.
#   [label]     names the local output directory (default: r1)
#
# Environment:
#   REMOTE_IP   the remote's public address, if it is not the host part of
#               <ssh-host> (e.g. when <ssh-host> is an alias)
#   OUT         local output directory (default: ./remote-e2e-<label>)
#   SKIP_SUITE=1  skip part A (the suite takes ~10 min on one vCPU)
#   P2P API STRAT HOOK  remote ports (defaults 29100 29180 29133 29190)
#
# Needs locally: go, jq, curl, ssh/scp with key-based (BatchMode) access.
set -uo pipefail
if [ $# -lt 1 ]; then
  sed -n '2,/^set /p' "$0" | sed '$d; s/^# \{0,1\}//'
  exit 2
fi
HOST=$1
ROUND=${2:-r1}
REPO=$(cd "$(dirname "$0")/.." && pwd)
S=$(realpath -m "${OUT:-./remote-e2e-$ROUND}")
P2P=${P2P:-29100} API=${API:-29180} STRAT=${STRAT:-29133} HOOK=${HOOK:-29190}
TOKEN=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
PASS=0 FAIL=0
ok()  { echo "  PASS  $*"; PASS=$((PASS+1)); }
bad() { echo "  FAIL  $*"; FAIL=$((FAIL+1)); }
check() { local d=$1; shift; if "$@"; then ok "$d"; else bad "$d"; fi; }
rsh() { ssh -o BatchMode=yes "$HOST" "$@"; }

for tool in go jq curl ssh scp; do
  command -v "$tool" >/dev/null || { echo "missing local tool: $tool" >&2; exit 2; }
done
VIP=${REMOTE_IP:-${HOST#*@}}
if ! [[ $VIP =~ ^[0-9.]+$ || $VIP == *:* ]]; then
  VIP=$(getent ahostsv4 "$VIP" | awk 'NR==1{print $1}')
fi
[ -n "$VIP" ] || { echo "cannot tell the remote's public IP; set REMOTE_IP" >&2; exit 2; }
RHOME=$(rsh 'printf %s "$HOME"') || { echo "ssh $HOST failed" >&2; exit 2; }
RD=$RHOME/dnas-e2e
echo "== remote $HOST ($VIP), remote dir $RD, local output $S"

mkdir -p "$S"; rm -rf "$S"/local; mkdir -p "$S/local"
echo "== build (linux/amd64)"
cd "$REPO" || exit 1
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$S/dnas" ./cmd/dnas || exit 1
go build -o "$S/dnas-local" ./cmd/dnas || exit 1
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -tags e2e -o "$S/e2e.test" ./e2e || exit 1
# Anchored patterns: an unanchored "pkill -f $RD/dnas" matches the remote shell
# running this very command and kills it.
rsh "pkill -f '^$RD/dnas' 2>/dev/null; rm -rf $RD; mkdir -p $RD/a $RD/pub $RD/hook"
scp -q "$S/dnas" "$S/e2e.test" "$HOST:$RD/" || exit 1

if [ "${SKIP_SUITE:-}" != 1 ]; then
echo "== part A: e2e suite on the remote (slow on one vCPU)"
rsh "cd $RD && DNAS_BIN=$RD/dnas timeout 3000 ./e2e.test -test.timeout 50m -test.v > suite.log 2>&1; echo EXIT \$? >> suite.log"
scp -q "$HOST:$RD/suite.log" "$S/suite.log"
grep -E '^(--- FAIL|FAIL|ok|PASS|EXIT)' "$S/suite.log" | tail -20
tail -1 "$S/suite.log" | grep -q 'EXIT 0' && ok "e2e suite on remote" || bad "e2e suite on remote (see $S/suite.log)"
fi

echo "== part B: cross-internet network"
rsh "pkill -f '^$RD/dnas'; mkdir -p $RD/a $RD/pub $RD/hook"
# Webhook receiver on the remote: one JSON line per delivery, headers + body.
rsh "cat > $RD/hook/recv.py" <<'PY'
import http.server, sys, json
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        b = self.rfile.read(int(self.headers.get('Content-Length', 0)))
        with open(sys.argv[2], 'a') as f:
            f.write(json.dumps({'ts': self.headers.get('X-DNAS-Timestamp'), 'sig': self.headers.get('X-DNAS-Signature'), 'body': b.decode()}) + '\n')
        self.send_response(200); self.end_headers()
    def log_message(self, *a): pass
http.server.HTTPServer(('127.0.0.1', int(sys.argv[1])), H).serve_forever()
PY
# setsid -f + redirected stdio: a background job holding the ssh session's
# descriptors keeps ssh from ever returning.
rsh "cd $RD/hook && setsid -f python3 -I recv.py $HOOK hooks.jsonl </dev/null >/dev/null 2>&1"

start_remote() {
  rsh "cd $RD/a && DNAS_WALLET_PLAINTEXT=1 DNAS_API_TOKEN=$TOKEN DNAS_WEBHOOK_SECRET=hooksecret setsid -f $RD/dnas node -regtest \
    -listen 0.0.0.0:$P2P -advertise $VIP:$P2P -api 127.0.0.1:$API -stratum 127.0.0.1:$STRAT \
    -webhook http://127.0.0.1:$HOOK/ -db chain.db -wallet w.json </dev/null >> node.log 2>&1"
}
# Node A (remote): public P2P, loopback API with a token, stratum, signed webhooks.
start_remote
# Node B (local): dials A across the internet.
LAPI=127.0.0.1:29280
( cd "$S/local" && DNAS_WALLET_PLAINTEXT=1 exec "$S/dnas-local" node -regtest -listen 127.0.0.1:29200 \
   -api $LAPI -peers "$VIP:$P2P" -db chain.db -wallet w.json </dev/null > node.log 2>&1 ) &
LPID=$!
cleanup() {
  kill $LPID 2>/dev/null
  rsh "pkill -f '^$RD/dnas'; pkill -f '^python3 -I recv.py'; rm -rf $RD" 2>/dev/null
}
trap cleanup EXIT

ra() { rsh "curl -s -H 'Authorization: Bearer $TOKEN' -H 'Content-Type: application/json' $* "; }  # remote API call
la() { curl -s -H 'Content-Type: application/json' "$@"; }                                         # local API call
for _ in $(seq 1 40); do la "http://$LAPI/info" >/dev/null 2>&1 && rsh "curl -sf 127.0.0.1:$API/info" >/dev/null 2>&1 && break; sleep 1; done

# Part B needs the remote's P2P port reachable from here. A host firewall
# (ufw on a stock VPS) silently dropping it used to surface as a dozen unrelated
# peering/sync/relay failures, ~20 minutes later; say what is wrong instead.
if ! timeout 5 bash -c "</dev/tcp/$VIP/$P2P" 2>/dev/null; then
  bad "remote P2P port $VIP:$P2P reachable from here"
  echo "     the node is up on the remote, but $P2P/tcp does not answer from here: a firewall"
  echo "     is dropping it (on the remote, e.g. 'ufw allow $P2P/tcp'; or set P2P to an open port)."
  echo "     part B needs it, so it is skipped."
  echo; echo "== $ROUND: $PASS passed, $FAIL failed  (logs in $S)"
  exit 1
fi

echo "-- security defaults"
check "API not reachable from the internet (loopback bind)" bash -c "! curl -s -m 5 http://$VIP:$API/info >/dev/null"
rsh "cd $RD/pub && DNAS_WALLET_PLAINTEXT=1 timeout 10 $RD/dnas node -regtest -listen 127.0.0.1:29101 -api 0.0.0.0:29181 -db c.db -wallet w.json </dev/null > refuse.log 2>&1; echo rc=\$? >> refuse.log"
check "public API bind without token refused at startup" rsh "grep -q 'without DNAS_API_TOKEN' $RD/pub/refuse.log && ! grep -q rc=124 $RD/pub/refuse.log && ! grep -q rc=0 $RD/pub/refuse.log"
code=$(rsh "curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{\"n\":1}' 127.0.0.1:$API/generate")
check "write without token -> 401 (got $code)" test "$code" = 401
code=$(rsh "curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Authorization: Bearer $TOKEN' -H 'Content-Type: text/plain' -d '{\"n\":1}' 127.0.0.1:$API/generate")
check "text/plain write -> 415 (got $code)" test "$code" = 415
code=$(rsh "curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Authorization: Bearer $TOKEN' -H 'Content-Type: application/json' -H 'Origin: http://evil.example' -d '{\"n\":1}' 127.0.0.1:$API/generate")
check "cross-origin write -> 403 (got $code)" test "$code" = 403
code=$(rsh "curl -s -o /dev/null -w '%{http_code}' -H 'Host: attacker.example' 127.0.0.1:$API/info")
check "foreign Host header refused (DNS rebinding) (got $code)" test "$code" != 200
code=$(rsh "curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d '{\"count\":1}' 127.0.0.1:$API/wallet/hd")
check "/wallet/hd needs the token (got $code)" test "$code" = 401 -o "$code" = 403

echo "-- peering + sync across the internet"
for _ in $(seq 1 30); do [ "$(la http://$LAPI/peers | jq 'length')" -ge 1 ] 2>/dev/null && break; sleep 1; done
check "local node connected to remote node" test "$(la http://$LAPI/peers | jq 'length')" -ge 1
PI=$(la http://$LAPI/peers | jq -c '.[0] | {version, serves_blocks, ping_ms, best_height}')
echo "     peer info: $PI"
check "negotiated protocol v3 with serves_blocks" bash -c "echo '$PI' | jq -e '.version==3 and .serves_blocks==true' >/dev/null"
ra -X POST -d "'{\"n\":20}'" 127.0.0.1:$API/generate >/dev/null
for _ in $(seq 1 60); do [ "$(la http://$LAPI/info | jq .height)" = 20 ] && break; sleep 1; done
check "local synced 20 remote blocks" test "$(la http://$LAPI/info | jq .height)" = 20

echo "-- payment local -> remote"
LADDR=$(la http://$LAPI/address | jq -r .address)
AADDR=$(ra 127.0.0.1:$API/address | jq -r .address)
la -X POST -d '{"n":5}' http://$LAPI/generate >/dev/null
for _ in $(seq 1 60); do [ "$(ra 127.0.0.1:$API/info | jq .height)" = 25 ] && break; sleep 1; done
check "remote received 5 local blocks (height 25)" test "$(ra 127.0.0.1:$API/info | jq .height)" = 25
SEND=$(la -X POST -H 'Idempotency-Key: k1' -d "{\"to\":\"$AADDR\",\"amount\":100000000,\"fee\":1000000}" http://$LAPI/send)
TX=$(echo "$SEND" | jq -r .hash)
SEND2=$(la -X POST -H 'Idempotency-Key: k1' -d "{\"to\":\"$AADDR\",\"amount\":100000000,\"fee\":1000000}" http://$LAPI/send)
check "idempotent retry returns the same tx" test "$(echo "$SEND2" | jq -r .hash)" = "$TX"
PV=$(la "http://$LAPI/pending/$LADDR")
check "/pending shows the queued debit" bash -c "echo '$PV' | jq -e '.pending_debit==101000000 and .next_nonce==1' >/dev/null"
T0=$(date +%s)
for _ in $(seq 1 60); do [ "$(rsh "curl -s -o /dev/null -w '%{http_code}' 127.0.0.1:$API/tx/$TX")" = 200 ] && break; sleep 1; done
check "tx relayed to remote node ($(( $(date +%s)-T0 ))s)" test "$(rsh "curl -s -o /dev/null -w '%{http_code}' 127.0.0.1:$API/tx/$TX")" = 200
ra -X POST -d "'{\"n\":1}'" 127.0.0.1:$API/generate >/dev/null
for _ in $(seq 1 40); do [ "$(la http://$LAPI/info | jq .height)" = 26 ] && break; sleep 1; done
check "payment confirmed on remote (proof 200)" test "$(rsh "curl -s -o /dev/null -w '%{http_code}' 127.0.0.1:$API/proof/$TX")" = 200
code=$(curl -s -o /dev/null -w '%{http_code}' "http://$LAPI/proof/$TX")
check "local serves an inclusion proof (got $code)" test "$code" = 200
code=$(curl -s -o /dev/null -w '%{http_code}' "http://$LAPI/proof/00ff")
check "unknown tx proof -> 404 (got $code)" test "$code" = 404

echo "-- peer metrics populated after traffic"
# The RTT is sampled on the ping cadence, so it may take a moment; it is
# checked here, before the seed restart below replaces the session.
for _ in $(seq 1 45); do
  PI2=$(la http://$LAPI/peers | jq -c '.[0] | {ping_ms, min_ping_ms, best_height, bytes_in}')
  echo "$PI2" | jq -e '.min_ping_ms>0' >/dev/null 2>&1 && break; sleep 2
done
echo "     $PI2"
check "peer best_height tracks the remote tip" bash -c "echo '$PI2' | jq -e '.best_height>=26' >/dev/null"
check "peer bytes_in counted" bash -c "echo '$PI2' | jq -e '.bytes_in>0' >/dev/null"
check "ping RTT measured (min_ping_ms > 0)" bash -c "echo '$PI2' | jq -e '.min_ping_ms>0' >/dev/null"
check "no spurious reorgs recorded during linear sync" test "$(la http://$LAPI/reorgs | jq .total)" = 0

echo "-- SSE replay"
EV=$(timeout 4 curl -sN -H 'Last-Event-ID: 1' "http://$LAPI/events" 2>/dev/null)
check "SSE replays events after Last-Event-ID with ids" bash -c "echo \"\$0\" | grep -q '^id: ' " "$EV"

echo "-- webhooks (HMAC)"
sleep 2
HV=$(rsh "cd $RD/hook && python3 -I -c '
import json,hmac,hashlib
n=ok=0
for l in open(\"hooks.jsonl\"):
    d=json.loads(l); n+=1
    want=\"sha256=\"+hmac.new(b\"hooksecret\",(d[\"ts\"]+\".\"+d[\"body\"]).encode(),hashlib.sha256).hexdigest()
    ok+= d[\"sig\"]==want
print(n,ok)'")
echo "     webhook deliveries / valid signatures: $HV"
check "webhooks delivered and HMAC-signed" bash -c "set -- $HV; [ \$1 -gt 0 ] && [ \$1 = \$2 ]"

echo "-- stratum: subscribe required first"
SR=$(rsh "printf '{\"id\":1,\"method\":\"mining.authorize\",\"params\":[\"$AADDR\",\"x\"]}\n' | timeout 3 nc -q 2 127.0.0.1 $STRAT")
echo "     $SR"
check "authorize before subscribe refused" bash -c "echo '$SR' | grep -q '\"error\":\[25\|subscribe'"

echo "-- metrics"
M=$(ra 127.0.0.1:$API/metrics)
for m in dnas_p2p_bytes_in dnas_ban_entries dnas_state_flush_failures dnas_p2p_msgs_in; do
  check "metric $m exported" bash -c "echo \"\$0\" | grep -q '^$m'" "$M"
done

echo "-- P2P: unreachable gossip does not pin outbound slots"
rsh "cd $RD/pub && rm -f *; DNAS_WALLET_PLAINTEXT=1 setsid -f $RD/dnas node -regtest -listen 127.0.0.1:29102 -api 127.0.0.1:29182 \
  -peers 10.255.255.1:3000,10.255.255.2:3000 -db c.db -wallet w.json </dev/null > node.log 2>&1"
for _ in $(seq 1 40); do rsh "grep -q 'stopped dialing' $RD/pub/node.log" && break; sleep 10; done
rsh "grep -E 'stopped dialing' $RD/pub/node.log | head -2"
check "dial loops to dead seeds give up and free their slot" rsh "grep -q 'stopped dialing' $RD/pub/node.log"

echo "-- seed restart: local node reconnects after giving up on a dead seed"
rsh "pkill -f '^$RD/dnas node -regtest -listen 0.0.0.0'"
for _ in $(seq 1 40); do grep -q 'stopped dialing' "$S/local/node.log" && break; sleep 10; done
check "local node gave up on the stopped seed" grep -q 'stopped dialing' "$S/local/node.log"
start_remote
T0=$(date +%s)
for _ in $(seq 1 60); do [ "$(la http://$LAPI/peers | jq 'length')" -ge 1 ] 2>/dev/null && break; sleep 5; done
check "local node re-dialed the restarted seed ($(( $(date +%s)-T0 ))s)" test "$(la http://$LAPI/peers | jq 'length')" -ge 1
H=$(la http://$LAPI/info | jq .height)
ra -X POST -d "'{\"n\":2}'" 127.0.0.1:$API/generate >/dev/null
for _ in $(seq 1 30); do [ "$(la http://$LAPI/info | jq .height)" = $((H+2)) ] && break; sleep 1; done
check "chain persisted across seed restart and syncs again" test "$(la http://$LAPI/info | jq .height)" = $((H+2))

echo "-- address scope + log hygiene"
check "remote never recorded the local node's loopback address" rsh "! grep -q '127.0.0.1:29200' $RD/a/node.log"
check "linear sync not logged as reorgs on the local node" bash -c "! grep -q 'reorged onto fork' '$S/local/node.log'"

echo "-- logs: panics"
check "no panic in remote node logs" bash -c "! ssh -o BatchMode=yes $HOST 'grep -l panic $RD/a/node.log $RD/pub/node.log' 2>/dev/null | grep -q ."
check "no panic in local node log" bash -c "! grep -q panic '$S/local/node.log'"
rsh "cat $RD/a/node.log" > "$S/remote-node.log"; cp "$S/local/node.log" "$S/local-node.log"

echo; echo "== $ROUND: $PASS passed, $FAIL failed  (logs in $S)"
[ "$FAIL" = 0 ]
