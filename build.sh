#!/usr/bin/env bash
# MiniMCSM 发布构建脚本(Git Bash / Linux 均可运行)
# 用法: ./build.sh            —— 版本号取 internal/protocol/protocol.go 中的 var Version
#       VERSION=1.4.0 ./build.sh —— 显式指定版本号
set -euo pipefail

log()  { printf '%s\n' "$*"; }
die()  { printf '错误: %s\n' "$*" >&2; exit 1; }

cd "$(dirname "$0")"

# 1. 版本号来源
if [ -z "${VERSION:-}" ]; then
  VERSION="$(grep -E 'var Version = "' internal/protocol/protocol.go | head -n1 | sed -E 's/.*"([^"]+)".*/\1/')"
  [ -n "$VERSION" ] || die "无法从 internal/protocol/protocol.go 提取版本号"
fi
log "构建版本: $VERSION"

MODULE="gitee.com/cyanbukkit/minimcsm"
LDFLAGS="-s -w -X $MODULE/internal/protocol.Version=$VERSION"
OUT_DIR="dist"
mkdir -p "$OUT_DIR"

# 2. 交叉编译 linux/amd64 与 linux/arm64
for arch in amd64 arm64; do
  out="$OUT_DIR/minimcsm-linux-$arch"
  log "构建 $out ..."
  GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags="$LDFLAGS" -o "$out" ./cmd/minimcsm
done

# 3. 生成 .sha256
sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    (cd "$OUT_DIR" && sha256sum "$1")
  elif command -v shasum >/dev/null 2>&1; then
    (cd "$OUT_DIR" && shasum -a 256 "$1")
  else
    die "需要 sha256sum 或 shasum 之一"
  fi
}

AMD64_SHA=""
ARM64_SHA=""
for arch in amd64 arm64; do
  file="minimcsm-linux-$arch"
  line="$(sha256_of "$file")"
  printf '%s\n' "$line" > "$OUT_DIR/$file.sha256"
  hash="${line%% *}"
  if [ "$arch" = "amd64" ]; then AMD64_SHA="$hash"; else ARM64_SHA="$hash"; fi
done

# 4. 生成 version.json
PUBLISHED="$(date +%Y-%m-%d)"
cat > "$OUT_DIR/version.json" <<EOF
{
  "version": "$VERSION",
  "published": "$PUBLISHED",
  "binaries": {
    "linux-amd64": {"file": "minimcsm-linux-amd64", "sha256": "$AMD64_SHA"},
    "linux-arm64": {"file": "minimcsm-linux-arm64", "sha256": "$ARM64_SHA"}
  }
}
EOF

# 5. 摘要
log ""
log "构建完成,产物:"
for arch in amd64 arm64; do
  file="$OUT_DIR/minimcsm-linux-$arch"
  size="$(wc -c < "$file" | tr -d ' ')"
  hash="$(cut -d' ' -f1 "$file.sha256")"
  log "  $file  ${size} bytes  sha256=$hash"
done
log "  $OUT_DIR/version.json"
