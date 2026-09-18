#!/usr/bin/env bash
# fs_metadata 对拍：TAP HTTP 基线 vs POC 进程内共享 PIT
# 6h 基线被 TAP 64MiB 字节预算截断（2016/4320），对拍取 POC 时间降序前 N 条同口径比较。
set -euo pipefail
OUT="${1:-/tmp/poc-fsmeta}"
fail=0

baseline_records() {
  jq -c 'select(type=="object" and .type=="records") | .data.records[]' "$1"
}

compare_case() {
  local name="$1" base_limit="$2"
  baseline_records "$OUT/baseline-$name-r1.ndjson" | jq -s -S 'sort_by(.time)' > "$OUT/cmp-base-$name.json"
  if [ "$base_limit" = "full" ]; then
    jq -s -S 'sort_by(.time)' "$OUT/$name.ndjson" > "$OUT/cmp-poc-$name.json"
  else
    head -n "$base_limit" "$OUT/$name.ndjson" | jq -s -S 'sort_by(.time)' > "$OUT/cmp-poc-$name.json"
  fi

  local nbase npoc
  nbase=$(jq 'length' "$OUT/cmp-base-$name.json")
  npoc=$(jq 'length' "$OUT/cmp-poc-$name.json")
  if [ "$nbase" != "$npoc" ]; then
    echo "records_match=$name FAIL count base=$nbase poc=$npoc"
    fail=1
    return
  fi
  if diff -q <(jq -S -c 'sort[]' "$OUT/cmp-base-$name.json") <(jq -S -c 'sort[]' "$OUT/cmp-poc-$name.json") >/dev/null; then
    echo "records_match=$name OK count=$npoc"
  else
    echo "records_match=$name FAIL content diff"
    diff <(jq -S -c 'sort[]' "$OUT/cmp-base-$name.json") <(jq -S -c 'sort[]' "$OUT/cmp-poc-$name.json") | head -6
    fail=1
  fi
}

compare_case "fsmeta-1h" "full"
compare_case "fsmeta-6h" "2016"
echo "=== baseline metrics ==="
cat "$OUT/baseline-report.jsonl"
echo "=== poc metrics ==="
jq -c '.[] | {case, records, pit_opens, search_calls, elapsed_ms}' "$OUT/report.json"
echo "=== baseline 6h stop_reason ==="
jq -r 'select(type=="object" and .type=="done") | .data | {status, complete, stop_reason, returned, truncated, bytes}' "$OUT/baseline-fsmeta-6h-r1.ndjson"
exit "$fail"
