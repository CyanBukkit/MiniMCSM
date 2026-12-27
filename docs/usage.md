# MiniMCSM 1.3.3 安装与批量开服编排

开源仓库：[GitHub](https://github.com/CyanBukkit/MiniMCSM) · [Gitee](https://gitee.com/cyanbukkit/MiniMCSM)。两种来源均支持安装和升级；默认仍使用 Gitee。

## GitHub 脚本安装与升级

在 Linux 服务器执行，支持 x86_64 / aarch64，无需 root：

```bash
curl -fsSL https://raw.githubusercontent.com/CyanBukkit/MiniMCSM/main/install.sh | MINIMCSM_SOURCE=github bash
```

没有 curl 时：

```bash
wget -qO- https://raw.githubusercontent.com/CyanBukkit/MiniMCSM/main/install.sh | MINIMCSM_SOURCE=github bash
```

`MINIMCSM_SOURCE=github` 必须放在管道右侧，传给执行安装脚本的 bash，否则脚本仍使用默认 Gitee 来源。脚本安装到 `~/.local/bin/minimcsm`，校验 SHA256 并注册用户级 systemd 服务；raw 下载失败或校验不符时，改用同一来源的仓库 ZIP 归档兜底。

跳过服务注册：

```bash
curl -fsSL https://raw.githubusercontent.com/CyanBukkit/MiniMCSM/main/install.sh | MINIMCSM_SOURCE=github bash -s -- --no-service
```

指定安装目录或分支：

```bash
curl -fsSL https://raw.githubusercontent.com/CyanBukkit/MiniMCSM/main/install.sh | MINIMCSM_SOURCE=github MINIMCSM_BIN_DIR="$HOME/apps/bin" MINIMCSM_REF=main bash
```

版本标签发布后，可将 `MINIMCSM_REF=main` 换为 `MINIMCSM_VERSION=1.3.3`，从 `v1.3.3` 标签安装。GitHub 默认分支为 `main`，Gitee 默认分支仍为 `master`。

已经安装 1.3.3 或更新版本后，可显式选择自我升级来源：

```bash
minimcsm self-update --source github --check
minimcsm self-update --source github
minimcsm self-update --source gitee --check
```

旧版尚不支持 `--source` 时，重新执行上述安装脚本即可升级。升级会重启 daemon，运行中的实例会中断，请安排停服窗口。

安装时的来源变量只对该次命令有效，不会自动改变后续升级的默认来源。需要长期使用 GitHub，可在 shell 配置中加入 `export MINIMCSM_SOURCE=github`。显式 `--source` 优先级最高；未指定时，依次使用 `MINIMCSM_MANIFEST_URL` 自定义清单、`MINIMCSM_SOURCE`、默认 Gitee。

## 原有 Gitee 脚本继续可用

```bash
curl -fsSL https://gitee.com/cyanbukkit/MiniMCSM/raw/master/install.sh | bash
minimcsm self-update --check
```

两个仓库的发布内容分别维护；本地构建并不代表远端已发布。

## 保存启动编排

1.3.3 新增 `plan` 命令，保存多个命名编排，各自记录启动顺序和固定间隔。先用原有 `create` 创建实例，再保存编排。

例如已有这些实例：

| 服务 | 示例实例名 |
| --- | --- |
| BC | `BC` |
| 起床战争服 | `bedwars` |
| 大厅服 | `lobby` |
| 登录服 | `login` |
| 生存服 | `survival` |

实例名沿用现有限制：1～64 位英文字母、数字、下划线或连字符。命令中的名称须换成 `minimcsm list` 显示的实际实例名。

按 **BC → 登录服 → 大厅服 → 生存服 → 起床战争服** 保存：

```bash
minimcsm plan save --name network --names BC,login,lobby,survival,bedwars --interval 90
```

以后只需一条命令：

```bash
minimcsm start --plan network
```

该命令从磁盘读取保存的编排，按顺序发送启动请求。每个请求返回后等待 90 秒再启动下一个，最后一项后不等待；支持 `--interval 0`。**固定间隔不代表服务就绪检查**，应按实际加载耗时设置。编排在当前 CLI 前台执行，关闭终端或中断命令会取消后续启动，已启动实例仍由 daemon 托管。

保存编排只校验名称、重复项和间隔，不要求 daemon 运行，也不检查实例是否存在。实际启动时，实例不存在、已运行或其他单项失败都会记录错误并继续；最终有失败则返回非零退出码，`--json` 含有按顺序排列的逐项 `results`。

## 调整顺序与管理编排

同名保存会整体替换原顺序和间隔；省略 `--interval` 时保存为默认 90 秒：

```bash
# 重新排序（把起床战争服放到生存服前）
minimcsm plan save --name network --names BC,login,lobby,bedwars,survival --interval 60

# 查看一个编排或所有编排
minimcsm plan show --name network
minimcsm plan list --json

# 仅本次使用 30 秒间隔，不修改保存值
minimcsm start --plan network --interval 30 --json

# 删除编排，实例配置、运行进程和日志不受影响
minimcsm plan remove --name network
```

配置保存在 `~/.config/minimcsm/plans/<编排名>.json`，设置了 `XDG_CONFIG_HOME` 时位于 `$XDG_CONFIG_HOME/minimcsm/plans/`。可手工调整 JSON 的 `names` 数组顺序与 `interval` 秒数，下次运行立即读取；无效文件会报错。实例被重命名或删除后，需要重新保存引用它的编排。

`start --plan`、`start --name`、`start --names` 三选一。编排不改变实例的 `autostart`、`autorestart` 配置，也不会自动接管 daemon 启动时的自启顺序。需要完全由编排控制时，创建实例不要加 `--autostart`，已有实例则通过 `update` 携带完整配置关闭自启。

原有单实例及临时批量命令继续支持：

```bash
minimcsm start --name BC
minimcsm start --names BC,login,lobby,survival,bedwars --interval 90
minimcsm stop --names bedwars,survival,lobby,login,BC --interval 10
```

## 本地验证

Linux + Go 1.24+：

```bash
go test ./...
bash build.sh
python3 tests/integration.py
```

集成验证会在独立临时目录创建 daemon 和测试进程，验证真实启动顺序与间隔；安装脚本测试使用模拟下载，覆盖两种来源的 raw、归档及校验失败兜底，不访问远端仓库或注册 systemd 服务。
