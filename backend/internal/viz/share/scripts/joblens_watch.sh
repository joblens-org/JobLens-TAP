#!/usr/bin/env bash
# 长作业观测：作业运行后仅触发一次 collect，终态按 coverage 分段读取。
set -euo pipefail
set +x

if (( $# != 4 )); then
  echo 'usage: joblens_watch.sh CLUSTER JOB_ID condor|slurm PRIVATE_OUTPUT_DIR' >&2
  exit 2
fi
cluster=$1 job=$2 scheduler=$3 output=$4
: "${JOBLENS_BASE_URL:?set JOBLENS_BASE_URL}"
: "${JOBLENS_TOKEN:?set JOBLENS_TOKEN}"
case $scheduler in condor|slurm) ;; *) echo 'unknown scheduler' >&2; exit 2;; esac
if [[ $scheduler == condor && ! $job =~ ^[0-9]+\.[0-9]+$ ]]; then
  echo 'Condor job_id must be <Cluster>.<Proc>, e.g. 9848641.0' >&2; exit 2
fi
for program in curl python3 jq; do command -v "$program" >/dev/null || { echo "missing $program" >&2; exit 2; }; done
if [[ $scheduler == condor ]]; then
  for program in condor_q condor_history; do command -v "$program" >/dev/null || { echo "missing $program" >&2; exit 2; }; done
else
  for program in squeue sacct; do command -v "$program" >/dev/null || { echo "missing $program" >&2; exit 2; }; done
fi
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ -f "$script_dir/joblens_fetch.py" ]] || { echo 'save joblens_fetch.py beside watcher' >&2; exit 2; }
: "${JOBLENS_POLL_SECONDS:=60}" "${JOBLENS_TAIL_WAIT_SECONDS:=30}" "${JOBLENS_MAX_WAIT_SECONDS:=0}"
for n in "$JOBLENS_POLL_SECONDS" "$JOBLENS_TAIL_WAIT_SECONDS" "$JOBLENS_MAX_WAIT_SECONDS"; do
  [[ $n =~ ^[0-9]+$ ]] || { echo 'wait times must be nonnegative seconds' >&2; exit 2; }
done
(( JOBLENS_POLL_SECONDS >= 10 )) || { echo 'poll interval must be >=10s' >&2; exit 2; }
mkdir -p -- "$output"
chmod 700 -- "$output"
output=$(cd -- "$output" && pwd)
export JOBLENS_CLUSTER="$cluster" JOBLENS_JOB="$job"
path=$(python3 - <<'PY'
import os
from urllib.parse import quote
print('/'.join(quote(os.environ[k], safe='') for k in ('JOBLENS_CLUSTER', 'JOBLENS_JOB')))
PY
)
base=${JOBLENS_BASE_URL%/}
api="$base/api/v2/agent/$JOBLENS_TOKEN"
# URL 只交给 curl 的标准输入，避免令牌出现在进程参数列表。
request() {
  printf 'url = "%s"\n' "$1" | curl --config - --fail --silent --show-error --connect-timeout 5 --max-time 30
}
request "$api/guide" >/dev/null
request "$api/data-intro/version" >/dev/null
request "$base/health" >/dev/null

state() {
  local data status
  if [[ $scheduler == condor ]]; then
    data=$(condor_q -json "$job") || data='[]'
    status=$(jq -r '.[0].JobStatus // empty' <<<"$data")
    if [[ -z $status ]]; then
      data=$(condor_history -json -match 1 "$job") || return 1
      status=$(jq -r '.[0].JobStatus // empty' <<<"$data")
    fi
    case $status in 2) echo running;; 3|4) echo terminal;; 1|5|6|7) echo waiting;; *) echo unknown;; esac
  else
    status=$(squeue -h -j "$job" -o '%T') || status=''
    if [[ -z $status ]]; then
      status=$(sacct -n -X -j "$job" -o State -P) || return 1
      status=${status%%$'\n'*}
      status=${status%%|*}
    fi
    case $status in
      RUNNING) echo running;;
      COMPLETED|FAILED|CANCELLED*|TIMEOUT|NODE_FAIL|BOOT_FAIL|PREEMPTED|OUT_OF_MEMORY|DEADLINE|REVOKED) echo terminal;;
      PENDING|CONFIGURING|SUSPENDED|COMPLETING|REQUEUED|REQUEUE_FED|RESIZING|STAGE_OUT) echo waiting;;
      *) echo unknown;;
    esac
  fi
}
# 比较采集前后的每采集器最新时间，只对确认推进的窄窗口读取完整原始记录。
confirm_new_sample() {
  request "$api/jobs/$path/coverage" >"$output/sample-coverage.json"
  python3 - "$output/baseline-coverage.json" "$output/sample-coverage.json" >"$output/sample-candidate.tsv" <<'PY_SAMPLE_WINDOW'
import json, sys
from datetime import datetime, timedelta, timezone
with open(sys.argv[1], encoding='utf-8') as stream:
    before = json.load(stream).get('collectors', {})
with open(sys.argv[2], encoding='utf-8') as stream:
    after = json.load(stream).get('collectors', {})
def parse(value):
    return datetime.fromisoformat(value.replace('Z', '+00:00')).astimezone(timezone.utc)
def fmt(value):
    return value.isoformat().replace('+00:00', 'Z')
for name in ('cpumem', 'new_io_usage', 'net', 'fs_metadata'):
    current = after.get(name, {})
    if not current.get('from') or not current.get('to'):
        continue
    old = before.get(name, {}).get('to')
    start = parse(old) if old else parse(current['from'])
    end = parse(current['to'])
    if old and end <= start:
        continue
    if start == end:
        end += timedelta(microseconds=1)
    print(f'{name}\t{fmt(start)}\t{fmt(end)}\t{fmt(parse(old)) if old else "-"}')
    break
PY_SAMPLE_WINDOW
  [[ -s "$output/sample-candidate.tsv" ]] || return 0
  local chosen from to old
  IFS=$'\t' read -r chosen from to old <"$output/sample-candidate.tsv"
  # fetcher 只在完整 done+EOF 时成功；失败/截断不代表新样本已就绪。
  if python3 "$script_dir/joblens_fetch.py" --mode stream --cluster "$cluster" --job "$job" \
      --collector "$chosen" --from "$from" --to "$to" --output "$output/new-sample.json"; then
    if python3 - "$output/new-sample.json" "$chosen" "$old" >"$output/new-sample-status.json" <<'PY_SAMPLE_CHECK'
import json, sys
from datetime import datetime, timezone
with open(sys.argv[1], encoding='utf-8') as stream:
    payload = json.load(stream)
def parse(value):
    return datetime.fromisoformat(value.replace('Z', '+00:00')).astimezone(timezone.utc)
old = parse(sys.argv[3]) if sys.argv[3] != '-' else None
for record in payload['records']:
    if record['collector'] == sys.argv[2] and (old is None or parse(record['time']) > old):
        print(json.dumps({'confirmed': True, 'collector': sys.argv[2], 'time': record['time']}))
        break
else:
    sys.exit(1)
PY_SAMPLE_CHECK
    then
      sample_state=confirmed
    fi
  fi
}

unconfirmed_sample() {
  printf '{"confirmed":false,"reason":"new sample not verified within confirmation window"}\n' >"$output/new-sample-status.json"
  echo 'new sample not verified; monitoring/final fetch can continue' >&2
  sample_state=unconfirmed
}

started=$(date +%s)
collected=0
sample_state=pending
collected_at=0
while :; do
  current=$(state) || { echo 'scheduler unavailable; state unknown' >&2; exit 1; }
  case $current in
    running)
      if (( !collected )); then
        request "$api/jobs/$path/coverage" >"$output/baseline-coverage.json"
        # POST body contains only cluster/job; the token remains on curl stdin.
        printf 'url = "%s"\n' "$api/collect" | curl --config - --fail --silent --show-error \
          --connect-timeout 5 --max-time 30 -H 'Content-Type: application/json' \
          --data "$(python3 -c 'import json,os;print(json.dumps({"cluster_name":os.environ["JOBLENS_CLUSTER"],"job_id":os.environ["JOBLENS_JOB"]}))')" >"$output/collect.json"
        if ! jq -e '.status == "accepted" and .recorded == true' "$output/collect.json" >/dev/null; then
          echo 'collect did not confirm recorded monitoring; inspect private collect.json' >&2
          exit 1
        fi
        collected=1
        collected_at=$(date +%s)
      fi;;
    terminal)
      (( collected )) || { echo 'job ended before collect; no new monitoring started' >&2; exit 2; }
      break;;
    waiting) ;;
    *) echo 'job not found in scheduler/history; cannot infer completion' >&2; exit 1;;
  esac
  if (( collected )) && [[ $sample_state == pending ]]; then
    elapsed=$(( $(date +%s) - collected_at ))
    if (( elapsed >= 10 && elapsed < 300 )); then
      confirm_new_sample
    elif (( elapsed >= 300 )); then
      unconfirmed_sample
    fi
  fi
  if (( JOBLENS_MAX_WAIT_SECONDS > 0 && $(date +%s) - started >= JOBLENS_MAX_WAIT_SECONDS )); then
    if (( collected )); then
      [[ $sample_state == pending ]] && unconfirmed_sample
      echo 'observation deadline reached; collection remains active' >&2
    else
      echo 'observation deadline reached before the job was running; collect not attempted' >&2
    fi
    exit 2
  fi
  sleep "$JOBLENS_POLL_SECONDS"
done
sleep "$JOBLENS_TAIL_WAIT_SECONDS"
if [[ $sample_state == pending ]]; then
  elapsed=$(( $(date +%s) - collected_at ))
  if (( elapsed >= 10 && elapsed < 300 )); then
    confirm_new_sample
  fi
  [[ $sample_state == pending ]] && unconfirmed_sample
fi
request "$api/jobs/$path/coverage" >"$output/coverage.json"
# 每一行独立窗口；无记录的采集器保留为显式缺口。
python3 - "$output/coverage.json" >"$output/windows.tsv" <<'PY'
import json, sys
from datetime import datetime, timedelta, timezone
with open(sys.argv[1], encoding='utf-8') as fh:
    data = json.load(fh)
def parse(s):
    return datetime.fromisoformat(s.replace('Z', '+00:00')).astimezone(timezone.utc)
def fmt(t):
    return t.isoformat().replace('+00:00', 'Z')
for collector in ('cpumem', 'new_io_usage', 'fs_metadata', 'net'):
    cov = data.get('collectors', {}).get(collector, {})
    if not cov.get('from') or not cov.get('to'):
        print(f'{collector}\tMISSING\tMISSING')
        continue
    start, end = parse(cov['from']), parse(cov['to'])
    if start == end:
        end += timedelta(microseconds=1)
    while start < end:
        stop = min(start + timedelta(hours=1), end)
        print(f'{collector}\t{fmt(start)}\t{fmt(stop)}')
        start = stop
PY
missing=0
index=0
while IFS=$'\t' read -r collector from to; do
  if [[ $from == MISSING ]]; then echo "no $collector samples in coverage" >&2; missing=1; continue; fi
  index=$((index + 1))
  python3 "$script_dir/joblens_fetch.py" --mode stream --cluster "$cluster" --job "$job" --collector "$collector" \
    --from "$from" --to "$to" --output "$output/$(printf '%04d' "$index")-$collector.json"
done <"$output/windows.tsv"
(( missing == 0 )) || exit 2
