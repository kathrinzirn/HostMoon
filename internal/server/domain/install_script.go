package domain

import "strings"

// ShellQuote 对单个参数执行严格的 POSIX 单引号转义，防止安装命令参数注入（R-8）。
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// InstallScriptSH 是自动探测 OS（Linux/macOS）与 CPU 架构（x86_64/amd64 & aarch64/arm64）、
// 强制 SHA-256 校验（工具缺失或摘要为空一律 fail-closed 中止，R-8）、
// 支持 --profile ops-lite/monitor-only/full 与 NAT 自定义端口的一键安装脚本。
const InstallScriptSH = `#!/bin/sh
set -eu

CONTROL=""
DOWNLOAD_BASE=""
TOKEN=""
CA_PIN=""
PROFILE="full"
NO_INBOUND="0"
LISTEN_PORT=""
ADVERTISE_ADDR=""
NO_SERVICE="0"
FOREGROUND="0"
DATA_DIR="/etc/hostmoon-agent"
BIN_PATH="/usr/local/bin/hostmoon-agent"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --control) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --control 参数值" >&2; exit 1; }; CONTROL="$2"; shift 2 ;;
    --download-base) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --download-base 参数值" >&2; exit 1; }; DOWNLOAD_BASE="$2"; shift 2 ;;
    --token) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --token 参数值" >&2; exit 1; }; TOKEN="$2"; shift 2 ;;
    --ca-pin) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --ca-pin 参数值" >&2; exit 1; }; CA_PIN="$2"; shift 2 ;;
    --profile) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --profile 参数值" >&2; exit 1; }; PROFILE="$2"; shift 2 ;;
    --no-inbound) NO_INBOUND="1"; shift 1 ;;
    --listen-port) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --listen-port 参数值" >&2; exit 1; }; LISTEN_PORT="$2"; shift 2 ;;
    --advertise-addr) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --advertise-addr 参数值" >&2; exit 1; }; ADVERTISE_ADDR="$2"; shift 2 ;;
    --no-service) NO_SERVICE="1"; shift 1 ;;
    --foreground) FOREGROUND="1"; shift 1 ;;
    --data-dir) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --data-dir 参数值" >&2; exit 1; }; DATA_DIR="$2"; shift 2 ;;
    --bin-path) [ "$#" -ge 2 ] || { echo "[HostMoon] 缺少 --bin-path 参数值" >&2; exit 1; }; BIN_PATH="$2"; shift 2 ;;
    *) echo "[HostMoon] 未知参数: $1" >&2; exit 1 ;;
  esac
done

hm_fetch() {
  URL="$1"
  OUT="$2"
  if command -v curl >/dev/null 2>&1; then
    if [ "$OUT" = "-" ]; then curl -fsSL "$URL"; else curl -fsSL "$URL" -o "$OUT"; fi
  elif command -v wget >/dev/null 2>&1; then
    if [ "$OUT" = "-" ]; then wget -qO- "$URL"; else wget -qO "$OUT" "$URL"; fi
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import sys,urllib.request; data=urllib.request.urlopen(sys.argv[1]).read(); sys.stdout.buffer.write(data) if sys.argv[2]=="-" else open(sys.argv[2],"wb").write(data)' "$URL" "$OUT"
  else
    echo "[HostMoon] 错误: 需要 curl、wget 或 python3 之一" >&2
    exit 1
  fi
}

if [ -z "$CONTROL" ] || [ -z "$DOWNLOAD_BASE" ] || [ -z "$TOKEN" ] || [ -z "$CA_PIN" ]; then
  echo "[HostMoon] 缺少必要参数: --control --download-base --token --ca-pin" >&2
  exit 1
fi

OS_RAW=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH_RAW=$(uname -m)

case "$OS_RAW" in
  linux) GOOS="linux" ;;
  darwin) GOOS="darwin" ;;
  *) echo "[HostMoon] 不支持的操作系统: $OS_RAW" >&2; exit 1 ;;
esac

case "$ARCH_RAW" in
  x86_64|amd64) GOARCH="amd64" ;;
  aarch64|arm64) GOARCH="arm64" ;;
  *) echo "[HostMoon] 不支持的 CPU 架构: $ARCH_RAW (仅支持 x64/amd64 与 ARM64)" >&2; exit 1 ;;
esac

echo "[HostMoon] 检测到目标平台: ${GOOS}/${GOARCH} (Profile: ${PROFILE})"
BIN_URL="${DOWNLOAD_BASE}/bootstrap/bin/hostmoon-agent-${GOOS}-${GOARCH}"
SHA_URL="${BIN_URL}.sha256"

TMP_BIN=$(mktemp)
trap 'rm -f "$TMP_BIN"' EXIT

echo "[HostMoon] 正在下载静态编译 Agent: ${BIN_URL}"
hm_fetch "$BIN_URL" "$TMP_BIN"
EXPECTED_SHA=$(hm_fetch "$SHA_URL" - | awk '{print $1}')

# R-8 fail-closed：缺失期望摘要或本机缺少 SHA-256 校验工具时立即中止安装
if [ -z "$EXPECTED_SHA" ]; then
  echo "[HostMoon] 错误: 未获取到有效的预期 SHA-256 摘要，中止安装" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL_SHA=$(sha256sum "$TMP_BIN" | awk '{print $1}')
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL_SHA=$(shasum -a 256 "$TMP_BIN" | awk '{print $1}')
else
  echo "[HostMoon] 错误: 本机未找到 sha256sum 或 shasum 校验工具，拒绝未经校验安装" >&2
  exit 1
fi

if [ -z "$ACTUAL_SHA" ] || [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
  echo "[HostMoon] 错误: 二进制 SHA-256 校验失败! 期望=$EXPECTED_SHA 实际=$ACTUAL_SHA" >&2
  exit 1
fi
echo "[HostMoon] 二进制校验通过 (SHA256=${ACTUAL_SHA})"

mkdir -p "$(dirname "$BIN_PATH")" "$DATA_DIR"
chmod 700 "$DATA_DIR"
mv "$TMP_BIN" "$BIN_PATH"
chmod 755 "$BIN_PATH"

set -- install --control "$CONTROL" --token "$TOKEN" --ca-pin "$CA_PIN" --profile "$PROFILE" --data-dir "$DATA_DIR"
if [ "$NO_INBOUND" = "1" ]; then
  set -- "$@" --no-inbound
fi
if [ -n "$LISTEN_PORT" ]; then
  set -- "$@" --listen-port "$LISTEN_PORT"
fi
if [ -n "$ADVERTISE_ADDR" ]; then
  set -- "$@" --advertise-addr "$ADVERTISE_ADDR"
fi
if [ "$NO_SERVICE" = "1" ]; then
  set -- "$@" --no-service
fi
if [ "$FOREGROUND" = "1" ]; then
  set -- "$@" --foreground
fi

exec "$BIN_PATH" "$@"
`
