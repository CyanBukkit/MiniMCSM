#!/usr/bin/env bash
# MiniMCSM 一键安装/升级脚本
# 用法: curl -fsSL https://gitee.com/cyanbukkit/MiniMCSM/raw/master/install.sh | bash
# GitHub: curl -fsSL https://raw.githubusercontent.com/CyanBukkit/MiniMCSM/main/install.sh | MINIMCSM_SOURCE=github bash
set -euo pipefail

log()  { printf '%s\n' "$*"; }
warn() { printf '警告: %s\n' "$*" >&2; }
die()  { printf '错误: %s\n' "$*" >&2; exit 1; }

NO_SERVICE=0
for arg in "$@"; do
  case "$arg" in
    --no-service) NO_SERVICE=1 ;;
    -h|--help)
      log "用法: $0 [--no-service]"
      log "环境变量: MINIMCSM_SOURCE(gitee|github) / MINIMCSM_VERSION / MINIMCSM_REF / MINIMCSM_BIN_DIR"
      exit 0 ;;
    *) die "未知参数: $arg" ;;
  esac
done

# 1. 架构识别
UNAME_M="$(uname -m)"
case "$UNAME_M" in
  x86_64)        ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "不支持的架构: $UNAME_M(仅支持 x86_64 / aarch64)" ;;
esac
BIN_NAME="minimcsm-linux-$ARCH"

# 2. 下载器选择
if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL "$1" -o "$2"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -qO "$2" "$1"; }
else
  die "需要 curl 或 wget 之一,均未找到"
fi

# 3. 可配置项
if [ -n "${MINIMCSM_VERSION:-}" ] && [ -z "${MINIMCSM_REF:-}" ]; then
  MINIMCSM_REF="v$MINIMCSM_VERSION"
fi
MINIMCSM_SOURCE="${MINIMCSM_SOURCE:-gitee}"
case "$MINIMCSM_SOURCE" in
  gitee)
    MINIMCSM_REF="${MINIMCSM_REF:-master}"
    RAW_BASE="${RAW_BASE:-https://gitee.com/cyanbukkit/MiniMCSM/raw/$MINIMCSM_REF}"
    ARCHIVE_URL="https://gitee.com/cyanbukkit/MiniMCSM/repository/archive/$MINIMCSM_REF.zip"
    ;;
  github)
    MINIMCSM_REF="${MINIMCSM_REF:-main}"
    RAW_BASE="${RAW_BASE:-https://raw.githubusercontent.com/CyanBukkit/MiniMCSM/$MINIMCSM_REF}"
    ARCHIVE_URL="https://api.github.com/repos/CyanBukkit/MiniMCSM/zipball/$MINIMCSM_REF"
    ;;
  *) die "不支持的来源: $MINIMCSM_SOURCE(仅支持 gitee / github)" ;;
esac
MINIMCSM_BIN_DIR="${MINIMCSM_BIN_DIR:-$HOME/.local/bin}"
TARGET="$MINIMCSM_BIN_DIR/minimcsm"

log "MiniMCSM 安装器(来源: $MINIMCSM_SOURCE, 架构: $ARCH, ref: $MINIMCSM_REF)"

TMPDIR_WORK="$(mktemp -d)"
cleanup() { rm -rf "$TMPDIR_WORK"; }
trap cleanup EXIT

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    die "需要 sha256sum 或 shasum 之一用于校验"
  fi
}

# 从 version.json 提取指定架构的 file 与 sha256(优先 python3,无则 grep/sed 兜底)
parse_manifest() {
  local file="$1" out_file="" out_sha=""
  if command -v python3 >/dev/null 2>&1; then
    read -r out_file out_sha <<EOF
$(python3 - "$file" "$ARCH" <<'PY'
import json,sys
with open(sys.argv[1], encoding="utf-8") as f:
    m = json.load(f)
b = m["binaries"]["linux-" + sys.argv[2]]
print(b["file"], b["sha256"])
PY
)
EOF
  else
    out_file="$(grep -o '"file"[[:space:]]*:[[:space:]]*"[^"]*"' "$file" | grep "linux-$ARCH" | head -n1 | sed -E 's/.*"file"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/')"
    [ -n "$out_file" ] || out_file="$BIN_NAME"
    out_sha="$(grep -A2 "linux-$ARCH" "$file" | grep -o '"sha256"[[:space:]]*:[[:space:]]*"[0-9a-fA-F]*"' | head -n1 | sed -E 's/.*"sha256"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/')"
  fi
  [ -n "$out_file" ] && [ -n "$out_sha" ] || return 1
  printf '%s %s\n' "$out_file" "$out_sha"
}

install_bin() {
  local src="$1" expect_sha="$2"
  local got
  got="$(sha256_of "$src")"
  if [ "${got,,}" != "${expect_sha,,}" ]; then
    return 1
  fi
  mkdir -p "$MINIMCSM_BIN_DIR"
  chmod 0755 "$src"
  cp "$src" "$TARGET.new"
  mv -f "$TARGET.new" "$TARGET"
  return 0
}

# 检测 daemon 是否在运行
daemon_was_running=0
if [ -x "$TARGET" ] && "$TARGET" ping >/dev/null 2>&1; then
  daemon_was_running=1
elif pgrep -f "[m]inimcsm daemon" >/dev/null 2>&1; then
  daemon_was_running=1
fi

FRESH_INSTALL=0
[ -e "$TARGET" ] || FRESH_INSTALL=1

ok=0
MANIFEST="$TMPDIR_WORK/version.json"
BIN_TMP="$TMPDIR_WORK/$BIN_NAME"

# 主路径:raw 下载
if fetch "$RAW_BASE/dist/version.json" "$MANIFEST" 2>/dev/null; then
  if parsed="$(parse_manifest "$MANIFEST")"; then
    m_file="${parsed%% *}"
    m_sha="${parsed##* }"
    log "目标版本文件: $m_file"
    if fetch "$RAW_BASE/dist/$m_file" "$BIN_TMP" 2>/dev/null; then
      if install_bin "$BIN_TMP" "$m_sha"; then
        ok=1
      else
        warn "主路径 SHA256 校验失败,尝试归档兜底"
      fi
    else
      warn "主路径二进制下载失败,尝试归档兜底"
    fi
  else
    warn "主路径清单解析失败,尝试归档兜底"
  fi
else
  warn "主路径清单下载失败,尝试归档兜底"
fi

# 兜底路径:仓库归档
if [ "$ok" -ne 1 ]; then
  log "使用仓库归档兜底: $ARCHIVE_URL"
  ZIP="$TMPDIR_WORK/archive.zip"
  fetch "$ARCHIVE_URL" "$ZIP" 2>/dev/null || die "归档下载也失败,请检查网络或 ref 是否正确"
  EXTRACT_DIR="$TMPDIR_WORK/archive"
  mkdir -p "$EXTRACT_DIR"
  if command -v unzip >/dev/null 2>&1; then
    unzip -q "$ZIP" -d "$EXTRACT_DIR" || die "解压归档失败"
  elif command -v python3 >/dev/null 2>&1; then
    python3 - "$ZIP" "$EXTRACT_DIR" <<'PY' || die "解压归档失败"
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as z:
    z.extractall(sys.argv[2])
PY
  else
    die "需要 unzip 或 python3 解压归档"
  fi
  # 归档根目录通常带一层目录(如 MiniMCSM-master)
  ROOT_DIR="$(find "$EXTRACT_DIR" -mindepth 1 -maxdepth 1 -type d | head -n1)"
  [ -n "$ROOT_DIR" ] || die "归档内容为空"
  ARC_MANIFEST="$ROOT_DIR/dist/version.json"
  ARC_BIN="$ROOT_DIR/dist/$BIN_NAME"
  [ -f "$ARC_MANIFEST" ] || die "归档中缺少 dist/version.json"
  [ -f "$ARC_BIN" ] || die "归档中缺少 dist/$BIN_NAME"
  parsed="$(parse_manifest "$ARC_MANIFEST")" || die "归档清单解析失败"
  m_sha="${parsed##* }"
  install_bin "$ARC_BIN" "$m_sha" || die "归档 SHA256 校验失败"
  ok=1
fi

[ "$ok" -eq 1 ] || die "安装失败"

# 6. daemon 运行中 → 更新后重启
if [ "$daemon_was_running" -eq 1 ]; then
  log "检测到守护进程在运行,正在重启..."
  (systemctl --user restart minimcsm 2>/dev/null) || \
    (pkill -f "[m]inimcsm daemon" 2>/dev/null; sleep 1; "$TARGET" ping >/dev/null 2>&1) || true
fi

# 7. 全新安装且未禁用服务注册 → 注册 systemd --user 服务
UNIT="$HOME/.config/systemd/user/minimcsm.service"
if [ "$NO_SERVICE" -eq 0 ] && command -v systemctl >/dev/null 2>&1 && [ ! -f "$UNIT" ]; then
  log "注册 systemd --user 服务..."
  if "$TARGET" install; then
    :
  else
    warn "服务注册失败,可稍后手动执行: $TARGET install"
  fi
else
  if [ "$NO_SERVICE" -eq 1 ]; then
    log "已按 --no-service 跳过服务注册。如需注册,请手动执行: $TARGET install"
  fi
fi

# 8. 输出版本与提示
INSTALLED_VER="$("$TARGET" version 2>/dev/null || echo unknown)"
log ""
log "安装完成: $INSTALLED_VER"
log "安装位置: $TARGET"
case ":$PATH:" in
  *":$MINIMCSM_BIN_DIR:"*) ;;
  *)
    # 不在 PATH:自动写入 shell 配置文件(幂等,已写过则跳过),并给出当前会话立即可用的命令
    EXPORT_LINE="export PATH=\"$MINIMCSM_BIN_DIR:\$PATH\""
    RC_UPDATED=""
    for rc in "$HOME/.bashrc" "$HOME/.zshrc"; do
      # .bashrc 不存在则创建;.zshrc 仅在该文件已存在(说明用户在用 zsh)时追加
      if [ -f "$rc" ] || [ "$rc" = "$HOME/.bashrc" ]; then
        if ! grep -qF "$MINIMCSM_BIN_DIR" "$rc" 2>/dev/null; then
          printf '\n# MiniMCSM: 将安装目录加入 PATH\n%s\n' "$EXPORT_LINE" >> "$rc"
          RC_UPDATED="$RC_UPDATED $rc"
        fi
      fi
    done
    if [ -n "$RC_UPDATED" ]; then
      log "已将 $MINIMCSM_BIN_DIR 写入 PATH 配置:$RC_UPDATED"
      log "当前终端立即生效请执行: export PATH=\"$MINIMCSM_BIN_DIR:\$PATH\"  (或重新登录)"
    else
      warn "$MINIMCSM_BIN_DIR 不在 PATH 中,请将其加入 PATH(如 ~/.bashrc)"
    fi
    ;;
esac
log ""
log "常用命令:"
log "  minimcsm create --name X --dir /path --command \"...\""
log "  minimcsm list"
log "  minimcsm logs --name X --follow"
log "  minimcsm self-update --check"
