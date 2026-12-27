# MiniMCSM

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

轻量级 Linux 用户态后台进程管理器 —— 单二进制、免 root、零依赖，让任意长驻命令行进程（游戏服务端、Java 应用、脚本）获得开机自启、崩溃自动重启、彩色控制台日志的托管能力。

## 简介

在 Linux 服务器上跑 Minecraft 服务端、Java 应用或任何需要长期存活的命令行程序时，通常只有两个极端：手写 systemd 服务（需要 root，配置繁琐），或者 screen/tmux（登出即丢失状态，没有自动重启）。

MiniMCSM 提供第三条路：**纯用户态**的进程托管。它由一个常驻守护进程（daemon）和一个命令行工具（CLI）组成，daemon 由 `systemd --user` 托管（无 systemd 的环境也能前台运行），全程不需要 root 权限、不监听任何网络端口。它原是 [CyanSSH](https://gitee.com/cyanbukkit/CyanSSH) 桌面管理工具的远程组件，现已独立开源，可完全脱离 CyanSSH 单独使用。

## 特性

- **纯用户态**：不碰 /etc、不要 sudo，所有数据都在自己的家目录下
- **开机自启**：daemon 注册为 `systemd --user` 服务，自动处理 linger（登出后仍运行）
- **PTY 彩色控制台**：子进程接入伪终端，`isatty()` 为真，Java/ncurses 类程序输出 ANSI 颜色原样保留；PTY 分配失败自动回退管道模式（功能不变，仅无颜色）
- **优雅停止**：默认先发 `^C`（可自定义停止指令）到进程 stdin，5 秒未退出发 SIGTERM，再 5 秒未退出递归 SIGKILL 全部后代进程，杜绝 `sh -c` 包裹下的孙子进程逃逸
- **强制停止**：`--force` 跳过优雅期，直接 SIGKILL 整个进程组
- **崩溃自动重启**：`--autorestart` 开启后进程意外退出自动拉起，内置 crash-loop 保护（60 秒内频繁崩溃自动暂停）
- **日志落盘**：每个实例日志独立保存，`logs --tail N` 回看历史、`--follow` 实时跟随
- **stdin 交互**：`send` 命令向运行中的实例写入一行指令，适合游戏控制台（如 `say hello`、`stop`）
- **程序集成友好**：核心命令支持 `--json` 输出，便于脚本和面板程序调用
- **自我升级**：内置 `self-update` 命令，从本仓库拉取最新版本，sha256 校验后原子替换并自动重启 daemon

## 快速安装

**1.3.3 新增：[GitHub 脚本安装、双来源升级与持久化批量开服编排教程](docs/usage.md)**。Gitee 安装方式继续保留。

一条命令完成下载、校验、安装、服务注册：

```bash
curl -fsSL https://gitee.com/cyanbukkit/MiniMCSM/raw/master/install.sh | bash
```

没有 curl 时用 wget：

```bash
wget -qO- https://gitee.com/cyanbukkit/MiniMCSM/raw/master/install.sh | bash
```

脚本会自动识别 x86_64 / aarch64 架构，从本仓库 `dist/` 下载对应二进制并做 sha256 校验，安装到 `~/.local/bin/minimcsm`，注册 `systemd --user` 服务（开机自启），并在安装目录不在 PATH 时自动写入 `~/.bashrc`（zsh 用户追加 `.zshrc`），当前终端执行提示的 `export` 命令或重新登录即可直接敲 `minimcsm`。

### 安装参数

| 方式 | 说明 |
| --- | --- |
| `MINIMCSM_VERSION=1.3.0` | 安装指定版本（对应 git tag `v1.3.0`），默认最新 master |
| `MINIMCSM_BIN_DIR=/opt/bin` | 自定义安装目录，默认 `$HOME/.local/bin` |
| `--no-service` | 只装二进制，跳过 systemd 服务注册（追加在 bash 之后：`... \| bash -s -- --no-service`） |

### 手动安装

```bash
mkdir -p ~/.local/bin
curl -fsSL -o ~/.local/bin/minimcsm \
  https://gitee.com/cyanbukkit/MiniMCSM/raw/master/dist/minimcsm-linux-amd64   # arm64 机器换成 minimcsm-linux-arm64
chmod +x ~/.local/bin/minimcsm
minimcsm install    # 注册 systemd --user 服务（可选）
```

## 快速上手

以托管一个 Minecraft 服务端为例：

```bash
# 创建实例（目录、启动命令、开机自启、崩溃自动重启）
minimcsm create --name mc --dir /home/user/mcserver \
  --command "java -jar server.jar nogui" --autostart --autorestart

# 启动
minimcsm start --name mc

# 实时跟随彩色控制台日志
minimcsm logs --name mc --follow

# 向游戏控制台发指令
minimcsm send --name mc --command "say hello"

# 优雅停止（默认向 stdin 发 ^C；Java 服务端建议配置 --stop-command "stop"）
minimcsm stop --name mc
```

## 命令参考

| 命令 | 说明 |
| --- | --- |
| `minimcsm daemon` | 前台运行守护进程（通常由 systemd 托管，一般不需要手动执行） |
| `minimcsm install` | 安装 systemd --user 服务并开机自启（含 linger） |
| `minimcsm uninstall` | 卸载 systemd --user 服务（不动 linger 设置） |
| `minimcsm create --name X --dir /path --command "..."` | 创建实例；可选 `--autostart` `--autorestart` `--stop-command "..."` |
| `minimcsm update --name X ...` | **编辑实例配置**（可 `--newname Y` 重命名）。注意：这是改实例，不是升级 minimcsm 本身 |
| `minimcsm start --name X` | 启动实例 |
| `minimcsm stop --name X [--force] [--stop-command "..."]` | 停止实例；`--force` 直接 SIGKILL |
| `minimcsm restart --name X [--force] [--stop-command "..."]` | 重启实例 |
| `minimcsm remove --name X` | 删除实例（先停止） |
| `minimcsm status --name X [--json]` | 查询单个实例状态 |
| `minimcsm list [--json]` | 列出所有实例 |
| `minimcsm logs --name X [--tail N] [--follow]` | 回看历史日志 / 实时跟随 |
| `minimcsm send --name X --command "..."` | 向实例 stdin 写入一行命令 |
| `minimcsm self-update [--check] [--yes] [--json]` | 检查/执行自我升级（从 Gitee 拉取最新版本） |
| `minimcsm ping [--json]` | 探测 daemon 存活并返回其运行版本 |
| `minimcsm version` | 打印版本号 |

面向程序集成的命令大多支持 `--json` 输出机器可解析结果（失败时输出 JSON 后以非零码退出）。

## 更新机制

版本号单一真相源在 `internal/protocol/protocol.go`，发布产物与清单在仓库 `dist/` 目录（`version.json` 记录版本号、发布日期和各架构二进制 sha256）。

```bash
minimcsm self-update --check    # 只检查有没有新版本
minimcsm self-update            # 交互确认后升级
minimcsm self-update --yes      # 免确认直接升级
```

升级流程：下载新二进制 → sha256 校验 → 原子替换自身 → 自动重启 daemon → ping 验证新版本。也可用 install.sh 随时重装/升级到指定版本。

## 工作原理

```
minimcsm CLI ──Unix socket──> minimcsm daemon ──PTY──> 被托管的进程实例
                 │                  │
   $XDG_RUNTIME_DIR/        systemd --user 托管      日志落盘
   minimcsm.sock            (Restart=always)     ~/.config/minimcsm/logs/
```

- CLI 与 daemon 通过 Unix socket 通信（单行 JSON 协议，见 `internal/protocol/`），不监听任何网络端口
- daemon 由 `systemd --user` 托管并自动重启；无 systemd 时可 `minimcsm daemon` 前台运行
- 每个实例以独立进程组 + PTY 启动，退出码、PID、启动时间实时可查

## 文件位置

| 路径 | 内容 |
| --- | --- |
| `~/.local/bin/minimcsm` | 二进制本体 |
| `~/.config/minimcsm/instances.json` | 实例配置（可手改，`list` 时会热加载） |
| `~/.config/minimcsm/logs/` | 各实例日志与 daemon.log |
| `~/.config/systemd/user/minimcsm.service` | systemd --user 单元 |
| `$XDG_RUNTIME_DIR/minimcsm.sock` | 通信 socket（无 XDG 时回退配置目录下） |

## 从源码构建

需要 Go 1.24+：

```bash
# 方式一：直接用 go build（以 amd64 为例）
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o minimcsm ./cmd/minimcsm

# 方式二：用发布脚本，产出 dist/ 全架构二进制 + sha256 + version.json
./build.sh
```

## 卸载

```bash
minimcsm uninstall                    # 移除 systemd 服务
rm -f ~/.local/bin/minimcsm           # 删除二进制
rm -rf ~/.config/minimcsm             # 删除配置与日志（可选）
```

## 与 CyanSSH 的关系

MiniMCSM 是 [CyanSSH](https://gitee.com/cyanbukkit/CyanSSH)（Windows 桌面 SSH 服务器管理工具）"Screen 管理"功能的远程组件：CyanSSH 会通过 SSH 自动把它部署到你的服务器并接管可视化管理。两者通过 `--json` 输出对接，但 MiniMCSM 本身不依赖 CyanSSH，完全可以作为独立的命令行进程管理器使用。

## License

[MIT](LICENSE) — Copyright (c) 2025 大庆方韵网络信息科技有限公司 (CyanSSH)

---

## English Summary

MiniMCSM is a lightweight, rootless process manager for Linux: a single static binary that supervises long-running commands (game servers, Java apps, scripts) from an unprivileged user account. A `systemd --user`-hosted daemon (no network ports) manages instances over a Unix socket with PTY-backed consoles, graceful-stop escalation (Ctrl+C → SIGTERM → recursive SIGKILL), crash auto-restart with loop protection, per-instance logs, and stdin injection for game consoles.

**Quick install:**

```bash
curl -fsSL https://gitee.com/cyanbukkit/MiniMCSM/raw/master/install.sh | bash
```

Then: `minimcsm create --name app --dir /path --command "..." --autostart --autorestart && minimcsm start --name app`. See the Chinese sections above for the full command reference.
