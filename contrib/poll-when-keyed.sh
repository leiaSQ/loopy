#!/usr/bin/env bash
# Waits for ~/.config/loopy.env (WMATA_API_KEY=...) to appear, then runs `loopy poll`,
# restarting it if it exits. A rejected key makes poll exit after one request, so the
# restart loop costs one call a minute, not a quota.
set -u
envfile="${LOOPY_ENV:-$HOME/.config/loopy.env}"
root="$(cd "$(dirname "$0")/.." && pwd)"
until [ -s "$envfile" ]; do sleep 30; done
set -a; . "$envfile"; set +a
# Polling starts first: the static GTFS can be fetched any time, a missed snapshot can't.
( "$root/loopy" fetch -data "$root/data" gtfs || true ) &
while true; do
  "$root/loopy" poll -data "$root/data" -stats 30m
  [ $? -eq 0 ] && exit 0
  sleep 60
done
