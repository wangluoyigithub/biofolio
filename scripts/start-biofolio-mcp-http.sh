#!/bin/sh
# Start the Biofolio MCP Streamable HTTP endpoint on a loopback or explicit
# private address. TLS, public binding and production NAS deployment are out of
# scope; put this behind an authenticated HTTPS reverse proxy when needed.
set -eu
: "${BIOFOLIO_URL:=http://127.0.0.1:18765/biology}"
: "${BIOFOLIO_MCP_HTTP_LISTEN:=127.0.0.1:18766}"
: "${BIOFOLIO_MCP_TOKEN:?请通过安全启动器注入至少 16 个字符的 BIOFOLIO_MCP_TOKEN}"
BIOFOLIO_BIN="${BIOFOLIO_MCP_BIN:-./biofolio-mcp}"
export BIOFOLIO_URL BIOFOLIO_MCP_HTTP_LISTEN BIOFOLIO_MCP_TOKEN
if [ -n "${BIOFOLIO_SESSION:-}" ]; then
  export BIOFOLIO_SESSION
else
  echo "biofolio-mcp-http: 未提供 BIOFOLIO_SESSION；仅适用于无账号本地模式，受密码保护的服务会返回 401" >&2
fi
exec "$BIOFOLIO_BIN" --http "$BIOFOLIO_MCP_HTTP_LISTEN"
