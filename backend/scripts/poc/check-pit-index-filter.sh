#!/usr/bin/env bash
# 验证: 一个 PIT 打开在多个 collector 索引上，search body 用 _index terms 过滤是否精确命中
# 只读操作；依赖 TEST_ES_URL / TEST_ES_USERNAME / TEST_ES_PASSWORD
set -euo pipefail
: "${TEST_ES_URL:?}"; : "${TEST_ES_USERNAME:?}"; : "${TEST_ES_PASSWORD:?}"

AUTH=(-u "$TEST_ES_USERNAME:$TEST_ES_PASSWORD")
IDX_A="${IDX_A:-cpumem_collector_2026.09.17}"
IDX_B="${IDX_B:-new_io_usage_collector_2026.09.17}"

# 1) 打开跨两个采集器索引的 PIT（ES 9.x：index 必须放 URL 路径，不能放 body）
PIT=$(curl -sS "${AUTH[@]}" -H 'Content-Type: application/json' \
  -X POST "$TEST_ES_URL/$IDX_A,$IDX_B/_pit?keep_alive=1m" | jq -r '.id')
[ -n "$PIT" ] && [ "$PIT" != "null" ] || { echo "FAIL: open pit"; exit 1; }
echo "pit_ok id_len=${#PIT}"

# 2) 共享 PIT 内用 _index 精确过滤，只取 A；同时验证 B 也能命中
for target in "$IDX_A" "$IDX_B"; do
  RESP=$(curl -sS "${AUTH[@]}" -H 'Content-Type: application/json' \
    -X POST "$TEST_ES_URL/_search" \
    -d "{\"size\":2,\"pit\":{\"id\":\"$PIT\",\"keep_alive\":\"1m\"},
         \"query\":{\"terms\":{\"_index\":[\"$target\"]}},
         \"sort\":[{\"@timestamp\":{\"order\":\"desc\"}},{\"_shard_doc\":\"asc\"}]}")
  if echo "$RESP" | jq -e '.error' >/dev/null 2>&1; then
    echo "FAIL: search error for $target: $(echo "$RESP" | jq -c '.error')"
    exit 2
  fi
  COUNT=$(echo "$RESP" | jq '.hits.hits | length')
  INDICES=$(echo "$RESP" | jq -r '[.hits.hits[]._index] | unique | join(",")')
  echo "hits=$COUNT indices=$INDICES"
  if [ "$INDICES" != "$target" ]; then
    echo "FAIL: _index filter leaked: $INDICES (want $target)"
    exit 2
  fi
done

# 3) 关闭 PIT
curl -sS "${AUTH[@]}" -X DELETE "$TEST_ES_URL/_pit" -H 'Content-Type: application/json' -d "{\"id\":\"$PIT\"}" >/dev/null
echo "OK: shared PIT + _index filter works; pit closed"
