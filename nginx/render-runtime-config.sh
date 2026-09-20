#!/bin/sh
# 将部署仓注入的 JOBLENS_API_BASE_URL 渲染为前端运行时配置（nginx 官方镜像入口执行，
# 见 Dockerfile 的 /docker-entrypoint.d/15-render-runtime-config.sh）。
# 仅接受同源绝对路径；未设置或非法时保留镜像内缺省文件（frontend/public/runtime-config.js），
# 使同一镜像可经重启容器切换站点前缀，无需重新构建。
set -eu

output="${RUNTIME_CONFIG_OUTPUT:-/usr/share/nginx/html/runtime-config.js}"
api_base="${JOBLENS_API_BASE_URL:-}"

# 第一层：拒绝控制字符/非 ASCII/空格（避免多行值绕过下方整行匹配）。
case "$api_base" in
  *[!\ -~]*) api_base="" ;;
esac

# 第二层：仅接受 / 开头、非 // 协议相对、长度受限、URL 路径安全字符。
if [ -n "$api_base" ]; then
  if [ "${#api_base}" -gt 200 ] ||
    ! printf '%s' "$api_base" | grep -Eq '^/[A-Za-z0-9._~!$&()*+,;=:@%/-]+$'; then
    api_base=""
  fi
  case "$api_base" in
    //*) api_base="" ;;
  esac
fi

if [ -z "$api_base" ]; then
  echo "joblens runtime-config: JOBLENS_API_BASE_URL 未设置或非法，保留缺省配置" >&2
  exit 0
fi

api_base="${api_base%/}"
mkdir -p "$(dirname "$output")"
printf 'window.__JOBLENS_RUNTIME_CONFIG__ = {"apiBaseUrl":"%s"};\n' "$api_base" > "$output"
echo "joblens runtime-config: apiBaseUrl=${api_base}"
