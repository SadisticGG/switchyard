#!/usr/bin/env bash
# Runs the benchmarks against the stand in bench/docker-compose.yml.
#   bench/run.sh overhead            # fixed rate, three targets   (RATE=500)
#   bench/run.sh stream              # streaming, three targets    (RATE=200)
#   bench/run.sh throughput full     # climbing rates on one target (RATES="1000 2000 ...")
set -euo pipefail
cd "$(dirname "$0")"
compose=(docker compose -f docker-compose.yml)
k6=("${compose[@]}" run --rm -T k6 run --quiet)

case "${1:-}" in
  overhead) "${k6[@]}" -e RATE="${RATE:-500}" -e DURATION="${DURATION:-60}" /k6/overhead.js ;;
  stream) "${k6[@]}" -e RATE="${RATE:-200}" /k6/stream.js ;;
  throughput)
    target="${2:?target: direct, proxy or full}"
    for rate in ${RATES:-1000 2000 3000 4000 5000 6000}; do
      "${k6[@]}" -e TARGET="$target" -e RATE="$rate" -e DURATION="${DURATION:-30}" /k6/throughput.js | tail -n 1
    done ;;
  *) sed -n '2,5p' "$0"; exit 2 ;;
esac
