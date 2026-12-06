#!/usr/bin/env bash
# Stop and remove a testnet deployed with scripts/testnet/deploy.sh.
#
# Usage:
#   scripts/testnet/teardown.sh <ssh-host> [--purge]
#
# Without --purge the services, units, binary and firewall openings are removed
# but the chains, wallets, node keys and secrets in /var/lib/dnas-testnet and
# /etc/dnas-testnet are KEPT, so a later deploy.sh resumes the same testnet with
# the same seed identities. --purge deletes those too (and the service user):
# the seeds' identities and any coin in their wallets are gone for good.
# Environment: the same port variables as deploy.sh.
set -euo pipefail
if [ $# -lt 1 ] || { [ $# -eq 2 ] && [ "$2" != --purge ]; } || [ $# -gt 2 ]; then
  sed -n '2,/^set /p' "$0" | sed '$d; s/^# \{0,1\}//'
  exit 2
fi
HOST=$1
PURGE=0; [ "${2:-}" = --purge ] && PURGE=1
SEED1_P2P=${SEED1_P2P:-19100} SEED2_P2P=${SEED2_P2P:-19200} FAUCET_PORT=${FAUCET_PORT:-19180}

{
  printf 'PURGE=%q S1P=%q S2P=%q FP=%q\n' "$PURGE" "$SEED1_P2P" "$SEED2_P2P" "$FAUCET_PORT"
  cat <<'REMOTE'
set -uo pipefail
for s in seed1 seed2; do
  systemctl disable --now "dnas-testnet-$s" >/dev/null 2>&1
  rm -f "/etc/systemd/system/dnas-testnet-$s.service"
done
systemctl daemon-reload
rm -rf /opt/dnas-testnet
if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q '^Status: active'; then
  for p in "$S1P" "$S2P" "$FP"; do ufw delete allow "$p/tcp" >/dev/null 2>&1; done
elif command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
  for p in "$S1P" "$S2P" "$FP"; do firewall-cmd -q --permanent --remove-port="$p/tcp" 2>/dev/null; done
  firewall-cmd -q --reload
fi
if [ "$PURGE" = 1 ]; then
  rm -rf /var/lib/dnas-testnet /etc/dnas-testnet
  userdel dnas-testnet 2>/dev/null
  echo "removed the testnet, its data, secrets and service user"
else
  echo "removed the services and binary; data kept in /var/lib/dnas-testnet and /etc/dnas-testnet (--purge to delete)"
fi
REMOTE
} | ssh -o BatchMode=yes "$HOST" 'if [ "$(id -u)" = 0 ]; then bash -s; else sudo -n bash -s; fi'
