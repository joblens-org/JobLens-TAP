#!/usr/bin/env bash
# smoke-joblens.sh — cmd/joblens 单体二进制冒烟检查（只读、不含任何凭证）。
#
# 覆盖三面（公网收敛后）：
#   TAP 数据面   GET /health   GET /data/timeseries（无凭证 → 401，证明未裸奔）
#   前端面       GET /auth/mode  GET /api/v2/joblens/health
#                POST /api/v2/joblens/job_monitor_data/stream
#                （验证路由存在；有会话时为 NDJSON 流，无凭证时为 401/422）
#
# 用法：
#   bash scripts/smoke-joblens.sh
#   BASE_URL=http://127.0.0.1:8080 SMOKE_TIMEOUT_SECONDS=5 bash scripts/smoke-joblens.sh
#
# 退出码：全部 PASS → 0；任一 FAIL → 1。
#
# 说明：
#   - /health 响应为 {"status":"healthy"}（统一探针，不含 ES/版本信息）。
#   - /data/timeseries 需 Bearer 访问令牌 + IP 白名单；无凭证预期 401。
#   - 详情流端点需要登录会话；无凭证时预期返回 401/422（而非 404）。
#     若返回 200，则额外校验 Content-Type 为 application/x-ndjson。
#   - 所有请求均为 GET/POST 只读查询，不写入、不触发采集、不携带凭证。
set -euo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
TIMEOUT="${SMOKE_TIMEOUT_SECONDS:-5}"
failures=0

pass() { printf 'PASS  %s\n' "$1"; }
fail() { printf 'FAIL  %s\n' "$1" >&2; failures=$((failures + 1)); }

# http_status METHOD PATH → 仅输出 HTTP 状态码（连接失败输出 000）。
http_status() {
  local method="$1" path="$2"
  curl -s -o /dev/null -w '%{http_code}' --max-time "$TIMEOUT" \
    -X "$method" "$BASE_URL$path" || true
}

# check_status NAME PATH EXPECTED_CODE...：命中任一期望码即 PASS。
check_status() {
  local name="$1" path="$2"
  shift 2
  local code want
  code="$(http_status GET "$path")"
  for want in "$@"; do
    if [ "$code" = "$want" ]; then
      pass "$name ($path → $code)"
      return
    fi
  done
  fail "$name ($path → $code，期望 $*)"
}

# 1) TAP 数据面（公网收敛：仅 health + timeseries）
check_status "TAP /health" /health 200
check_status "TAP /data/timeseries 无凭证被拒" /data/timeseries 401

# 2) 前端面 /auth/mode + viz /api/v2/joblens/health
check_status "viz /api/v2/joblens/health" /api/v2/joblens/health 200
mode_code="$(http_status GET /auth/mode)"
mode_body="$(curl -s --max-time "$TIMEOUT" "$BASE_URL/auth/mode" || true)"
if [ "$mode_code" = "200" ] && printf '%s' "$mode_body" | grep -q '"auth_mode"'; then
  pass "frontend /auth/mode (200, auth_mode 存在)"
else
  fail "frontend /auth/mode (code=$mode_code body=$mode_body)"
fi

# 3) 前端面详情流路由
stream_payload='{"jobId":"smoke-job","cluster_name":"smoke-cluster","start_time":"2026-01-01T00:00:00Z"}'
stream_headers="$(mktemp)"
stream_body="$(mktemp)"
trap 'rm -f "$stream_headers" "$stream_body"' EXIT

stream_code="$(curl -s -o "$stream_body" -D "$stream_headers" -w '%{http_code}' \
  --max-time "$TIMEOUT" -X POST \
  -H 'Content-Type: application/json' \
  --data "$stream_payload" \
  "$BASE_URL/api/v2/joblens/job_monitor_data/stream" || true)"

if [ "$stream_code" = "200" ]; then
  if grep -qi '^Content-Type: application/x-ndjson' "$stream_headers"; then
    pass "frontend stream (200, application/x-ndjson)"
  else
    fail "frontend stream (200 但缺少 NDJSON Content-Type)"
  fi
elif [ -n "$stream_code" ] && [ "$stream_code" != "000" ] && [ "$stream_code" != "404" ]; then
  # 无凭证的预期路径：401（external/oidc/passwd）或 422（dev/disabled 下参数校验）。
  pass "frontend stream (路由存在，无凭证 → $stream_code)"
else
  fail "frontend stream (code=$stream_code，路由缺失或服务不可达)"
fi

if [ "$failures" -ne 0 ]; then
  printf '\n%d check(s) failed\n' "$failures" >&2
  exit 1
fi
printf '\nall checks passed\n'
