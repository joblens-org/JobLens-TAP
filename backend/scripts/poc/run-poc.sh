#!/usr/bin/env bash
# POC 对拍：TAP HTTP 基线（第 1 轮）vs POC 进程内记录，按分支比较记录集合与顺序。
set -euo pipefail
OUT="${1:-/tmp/poc}"
fail=0

compare_branch() {
  local collector="$1" poc_file="$2" base_file="$3"
  jq -s "map(select(.type==\"records\") | .data.records[]) | map(select(.collector==\"$collector\"))" "$base_file" \
    | jq -S 'sort_by(.time)' > "$OUT/cmp-base-$collector.json"
  jq -s "map(select(.collector==\"$collector\"))" "$poc_file" \
    | jq -S 'sort_by(.time)' > "$OUT/cmp-poc-$collector.json"

  local nbase npoc
  nbase=$(jq 'length' "$OUT/cmp-base-$collector.json")
  npoc=$(jq 'length' "$OUT/cmp-poc-$collector.json")

  if [ "$nbase" != "$npoc" ]; then
    echo "records_match=$collector FAIL count base=$nbase poc=$npoc"
    fail=1
    return
  fi
  if diff -q <(jq -S -c 'sort[]' "$OUT/cmp-base-$collector.json") \
             <(jq -S -c 'sort[]' "$OUT/cmp-poc-$collector.json") >/dev/null; then
    echo "records_match=$collector OK count=$npoc"
  else
    echo "records_match=$collector FAIL content diff"
    diff <(jq -S -c 'sort[]' "$OUT/cmp-base-$collector.json") \
         <(jq -S -c 'sort[]' "$OUT/cmp-poc-$collector.json") | head -10
    fail=1
  fi
}

compare_branch cpumem "$OUT/cpu-raw-1h.ndjson" "$OUT/baseline-cpumem-r1.ndjson"
compare_branch new_io_usage "$OUT/io-bucket-1h.ndjson" "$OUT/baseline-new_io_usage-r1.ndjson"
compare_branch cpumem "$OUT/two-charts-1h.ndjson" "$OUT/baseline-cpumem-r1.ndjson"
compare_branch new_io_usage "$OUT/two-charts-1h.ndjson" "$OUT/baseline-new_io_usage-r1.ndjson"

cpu_med=$(jq -s 'map(.elapsed_ms) | sort | .[length/2|floor]' <(jq -c 'select(.collector=="cpumem")' "$OUT/baseline-report.jsonl"))
io_med=$(jq -s 'map(.elapsed_ms) | sort | .[length/2|floor]' <(jq -c 'select(.collector=="new_io_usage")' "$OUT/baseline-report.jsonl"))
poc_two=$(jq -r '.[] | select(.case=="two-charts-1h") | .elapsed_ms' "$OUT/report.json")
echo "baseline_cpumem_median_ms=$cpu_med baseline_new_io_median_ms=$io_med"
echo "poc_two_charts_ms=$poc_two poc_pit_opens=$(jq -r '.[] | select(.case=="two-charts-1h") | .pit_opens' "$OUT/report.json")"

exit "$fail"
