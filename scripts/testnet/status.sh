#!/usr/bin/env bash
# Report on a testnet deployed with scripts/testnet/deploy.sh.
#
# Usage:
#   scripts/testnet/status.sh <ssh-host>
#
# Shows, per seed: the service state, height, tip, peer count, mempool size and
# the last log lines; then the public faucet's /info as the world sees it
# (fetched from HERE, not from the host, so it also proves the port is open).
# Environment: the same port variables as deploy.sh, and PUBLIC_IP.
set -euo pipefail
if [ $# -ne 1 ]; then
  sed -n '2,/^set /p' "$0" | sed '$d; s/^# \{0,1\}//'
  exit 2
fi
HOST=$1
SEED1_P2P=${SEED1_P2P:-19100} SEED2_P2P=${SEED2_P2P:-19200} FAUCET_PORT=${FAUCET_PORT:-19180}
SEED1_API=${SEED1_API:-19101} SEED2_API=${SEED2_API:-19201}
rsh() { ssh -o BatchMode=yes "$HOST" "$@"; }
IP=${PUBLIC_IP:-${HOST#*@}}
if ! [[ $IP =~ ^[0-9.]+$ || $IP == *:* ]]; then
  IP=$(getent ahostsv4 "$IP" | awk 'NR==1{print $1}')
fi

{
  printf 'S1A=%q S2A=%q\n' "$SEED1_API" "$SEED2_API"
  cat <<'REMOTE'
ETC=/etc/dnas-testnet
api() { # seed port path
  local tok; tok=$(sed -n 's/^DNAS_API_TOKEN=//p' "$ETC/$1.env")
  curl -sf -m 5 -H "Authorization: Bearer $tok" "http://127.0.0.1:$2$3"
}
field() { grep -o "\"$1\":[^,}]*" | head -1 | cut -d: -f2- | tr -d '"'; }
for s in seed1:$S1A seed2:$S2A; do
  IFS=: read -r name port <<<"$s"
  echo "== $name: $(systemctl is-active dnas-testnet-$name 2>/dev/null || true)" \
       "(since $(systemctl show -p ActiveEnterTimestamp --value dnas-testnet-$name 2>/dev/null))"
  if info=$(api "$name" "$port" /info); then
    peers=$(api "$name" "$port" /peers | grep -o '"identity"' | wc -l)
    echo "   height $(printf '%s' "$info" | field height)  peers $peers" \
         " mempool $(printf '%s' "$info" | field mempool)  faucet $(printf '%s' "$info" | field faucet)"
  else
    echo "   API not answering"
  fi
  journalctl -u "dnas-testnet-$name" -n 5 --no-pager -o cat 2>/dev/null | sed 's/^/   | /'
done
REMOTE
} | rsh 'if [ "$(id -u)" = 0 ]; then bash -s; else sudo -n bash -s; fi'

echo "== public faucet http://$IP:$FAUCET_PORT/info"
if out=$(curl -sf -m 10 "http://$IP:$FAUCET_PORT/info"); then
  echo "   $out"
else
  echo "   NOT REACHABLE from here (service down, or the port is firewalled)"
fi
for p in "$SEED1_P2P" "$SEED2_P2P"; do
  if timeout 5 bash -c "exec 3<>/dev/tcp/$IP/$p" 2>/dev/null; then
    echo "== P2P $IP:$p reachable"
  else
    echo "== P2P $IP:$p NOT reachable from here"
  fi
done
