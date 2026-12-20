#!/usr/bin/env bash
# fs_metadata 宽文档基线：TAP /data/raw/stream（真实字段投影，page_size=auto → registry 推荐 4）
set -euo pipefail
: "${TAP_BASE_URL:?}"; : "${TAP_CLUSTER:?}"; : "${TEST_JOB_ID:?}"
OUT="${1:-/tmp/poc-fsmeta}"
ROUNDS="${ROUNDS:-3}"
FIELDS="data.job_metadata_ops_total,data.job_metadata_ops_rate,data.job_ops.op_name,data.job_ops.calls,data.job_ops.calls_rate,data.job_ops.errors,data.job_ops.success,data.job_ops.last_errno,data.job_ops.total_latency_ns,data.job_ops.max_latency_ns,data.job_ops.latency_hist,data.processes.pid,data.processes.metadata_ops_total,data.processes.metadata_ops_rate,data.processes.ops.errors"

mkdir -p "$OUT"
: > "$OUT/baseline-report.jsonl"
run_one() {
  local name="$1" from="$2" to="$3"
  for round in $(seq 1 "$ROUNDS"); do
    local file="$OUT/baseline-$name-r$round.ndjson"
    local start end bytes returned
    start=$(date +%s%3N)
    curl -sS -N -G "$TAP_BASE_URL/data/raw/stream" \
      --data-urlencode "cluster=$TAP_CLUSTER" \
      --data-urlencode "job=$TEST_JOB_ID" \
      --data-urlencode "collector=fs_metadata" \
      --data-urlencode "from=$from" \
      --data-urlencode "to=$to" \
      --data-urlencode "fields=$FIELDS" \
      --data-urlencode "flatten=true" \
      --data-urlencode "page_size=auto" \
      --data-urlencode "format=ndjson" \
      -o "$file"
    end=$(date +%s%3N)
    returned=$(jq -s -r '[.[] | select(.type=="done")][0].data.returned // 0' "$file")
    bytes=$(wc -c < "$file")
    echo "{\"case\":\"$name\",\"round\":$round,\"collector\":\"fs_metadata\",\"elapsed_ms\":$((end-start)),\"bytes\":$bytes,\"returned\":$returned}" >> "$OUT/baseline-report.jsonl"
  done
}

run_one "fsmeta-1h" "2026-09-12T08:00:00+08:00" "2026-09-12T09:00:00+08:00"
run_one "fsmeta-6h" "2026-09-12T08:00:00+08:00" "2026-09-12T14:00:00+08:00"
echo "baseline reports:"
cat "$OUT/baseline-report.jsonl"
