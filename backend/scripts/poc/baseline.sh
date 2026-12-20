#!/usr/bin/env bash
# POC 基线：现状上游形态——每分支一次 TAP /data/raw/stream（NDJSON），3 轮取中位。
set -euo pipefail
: "${TAP_BASE_URL:?}"; : "${TAP_CLUSTER:?}"; : "${TEST_JOB_ID:?}"
OUT="${1:-/tmp/poc}"
ROUNDS="${ROUNDS:-3}"
FROM="${POC_FROM:-2026-09-17T10:00:00+08:00}"
TO="${POC_TO:-2026-09-17T11:00:00+08:00}"

mkdir -p "$OUT"
: > "$OUT/baseline-report.jsonl"
for round in $(seq 1 "$ROUNDS"); do
  for collector in cpumem new_io_usage; do
    case "$collector" in
      cpumem) fields="data.summary.cpuPercent" ;;
      new_io_usage) fields="data.job_total.rchar,data.job_total.wchar,data.job_total.syscr,data.job_total.syscw,data.job_total.rchar_speed,data.job_total.wchar_speed,data.files.path,data.files.mount_point,data.files.fs_type,data.files.pos,data.files.total.rchar,data.files.total.wchar,data.files.total.syscr,data.files.total.syscw,data.files.total.rchar_speed,data.files.total.wchar_speed,data.files.processes.pid,data.files.processes.rchar,data.files.processes.wchar,data.files.processes.rchar_speed,data.files.processes.wchar_speed,data.processes.pid,data.processes.source,data.processes.alive,data.processes.rchar,data.processes.wchar,data.processes.rchar_speed,data.processes.wchar_speed" ;;
      *) fields="" ;;
    esac
    file="$OUT/baseline-$collector-r$round.ndjson"
    start=$(date +%s%3N)
    curl -sS -N -G "$TAP_BASE_URL/data/raw/stream" \
      --data-urlencode "cluster=$TAP_CLUSTER" \
      --data-urlencode "job=$TEST_JOB_ID" \
      --data-urlencode "collector=$collector" \
      --data-urlencode "from=$FROM" \
      --data-urlencode "to=$TO" \
      --data-urlencode "fields=$fields" \
      --data-urlencode "flatten=true" \
      --data-urlencode "page_size=auto" \
      --data-urlencode "format=ndjson" \
      -o "$file"
    end=$(date +%s%3N)
    returned=$(jq -s -r '[.[] | select(.type=="done")][0].data.returned // 0' "$file")
    bytes=$(wc -c < "$file")
    echo "{\"round\":$round,\"collector\":\"$collector\",\"elapsed_ms\":$((end-start)),\"bytes\":$bytes,\"returned\":$returned}" >> "$OUT/baseline-report.jsonl"
  done
done
echo "baseline reports:"
cat "$OUT/baseline-report.jsonl"
