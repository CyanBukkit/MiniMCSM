//go:build linux

/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: CLI 主入口(也是 daemon 入口),纯用户态,不越权、不监听网络端口
 */

package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"gitee.com/cyanbukkit/minimcsm/internal/client"
	"gitee.com/cyanbukkit/minimcsm/internal/config"
	"gitee.com/cyanbukkit/minimcsm/internal/daemon"
	"gitee.com/cyanbukkit/minimcsm/internal/protocol"
	"gitee.com/cyanbukkit/minimcsm/internal/updater"
)

// Version 程序版本号（引用 protocol.Version 单一真相源，避免 CLI/daemon 版本漂移）
var Version = protocol.Version

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	switch sub {
	case "daemon":
		runDaemon()
	case "install":
		runInstall()
	case "uninstall":
		runUninstall()
	case "create":
		runCreate(args)
	case "update":
		runUpdate(args)
	case "start", "stop", "restart", "remove", "status":
		runSimple(sub, args)
	case "list":
		runList(args)
	case "logs":
		runLogs(args)
	case "send":
		runSend(args)
	case "ping":
		runPing(args)
	case "self-update":
		runSelfUpdate(args)
	case "plan":
		runPlan(args)
	case "version", "-v", "--version":
		fmt.Println("minimcsm " + Version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "未知命令: %s\n\n", sub)
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`minimcsm ` + Version + ` — 用户态后台进程管理器

用法:
  minimcsm daemon                            前台运行守护进程(通常由 systemd 托管)
  minimcsm install                           安装 systemd --user 服务并开机自启
  minimcsm uninstall                         卸载 systemd --user 服务
  minimcsm create --name X --dir /path --command "..." [--autostart] [--autorestart] [--stop-command "..."]
  minimcsm update --name X [--newname Y] --dir /path --command "..." --autostart=true|false --autorestart=true|false [--stop-command "..."] [--json]
  minimcsm start   --name X
  minimcsm stop    --name X [--force] [--stop-command "..."]
  minimcsm start   --names X,Y,Z [--interval 90] [--json]
  minimcsm plan save --name network --names BC,login,lobby,survival,bedwars [--interval 90] [--json]
  minimcsm plan show|remove --name network [--json]
  minimcsm plan list [--json]
  minimcsm start   --plan network [--interval 90] [--json]
  minimcsm stop    --names X,Y,Z [--interval 90] [--force] [--stop-command "..."] [--json]
  minimcsm restart --name X [--force] [--stop-command "..."]
  minimcsm remove  --name X
  minimcsm status  --name X [--json]
  minimcsm list    [--json]
  minimcsm logs    --name X [--tail N] [--follow]
  minimcsm send    --name X --command "say hello"
  minimcsm self-update [--source gitee|github] [--check] [--yes] [--json]
  minimcsm version

批量行为:  按 --names 中的顺序依次操作，不预查目标运行状态。
           当前操作返回后等待 --interval 秒再执行下一项；未填或空值默认90秒。
           支持0秒，单项失败记录后继续，最后一项之后不等待。
           --plan 使用本地保存的启动顺序和间隔，可用 --interval 临时覆盖间隔。
           编排按请求顺序启动，不检测游戏服务是否已就绪；CLI 退出会中断后续启动。

stop 行为:  优雅停止会先发 --stop-command(空=实例配置或默认 Ctrl+C)到 stdin,
           等待5秒未退出则报错，保留进程，不自动升级为终止信号。
           --force 跳过优雅期直接 SIGKILL 进程组。

面向 CyanSSH 的命令支持 --json 输出机器可解析结果。
`)
}

// runDaemon 前台运行守护进程
func runDaemon() {
	if err := daemon.Run(config.SocketPath()); err != nil {
		fmt.Fprintln(os.Stderr, "守护进程错误:", err)
		os.Exit(1)
	}
}

// dial 建立到守护进程的连接(必要时自动拉起 daemon)
func dial() *client.Client {
	c, err := client.Dial()
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	return c
}

// emit 根据 asJSON 决定输出原始 JSON 还是人类可读文本
func emit(resp *protocol.Response, asJSON bool, humanMsg string) {
	if asJSON {
		data, _ := json.Marshal(resp)
		fmt.Println(string(data))
		if !resp.OK {
			os.Exit(1)
		}
		return
	}
	if !resp.OK {
		fmt.Fprintln(os.Stderr, "失败:", resp.Error)
		os.Exit(1)
	}
	if humanMsg != "" {
		fmt.Println(humanMsg)
	} else if resp.Message != "" {
		fmt.Println(resp.Message)
	}
}

// runCreate 创建实例
func runCreate(args []string) {
	fs := flag.NewFlagSet("create", flag.ExitOnError)
	name := fs.String("name", "", "实例名")
	dir := fs.String("dir", "", "工作目录(绝对路径)")
	command := fs.String("command", "", "启动命令行")
	autostart := fs.Bool("autostart", false, "守护进程启动时自动拉起")
	autoRestart := fs.Bool("autorestart", false, "进程退出后自动重启(用户主动停止除外)")
	stopCmd := fs.String("stop-command", "", "自定义停止指令(空=默认 ^C,可通过 stdin 触发优雅退出)")
	asJSON := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)

	if *name == "" || *dir == "" || *command == "" {
		fmt.Fprintln(os.Stderr, "错误: --name / --dir / --command 均为必填")
		os.Exit(1)
	}
	c := dial()
	defer c.Close()
	resp, err := c.Do(protocol.Request{
		Kind: protocol.KindCreate, Name: *name, Dir: *dir,
		Command: *command, Autostart: *autostart, AutoRestart: *autoRestart,
		StopCommand: *stopCmd,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	emit(resp, *asJSON, "")
}

// runUpdate 编辑/更新实例(可选重命名)
func runUpdate(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	name := fs.String("name", "", "当前实例名(定位用)")
	newName := fs.String("newname", "", "新实例名(非空表示重命名)")
	dir := fs.String("dir", "", "工作目录(绝对路径)")
	command := fs.String("command", "", "启动命令行")
	autostart := fs.Bool("autostart", false, "守护进程启动时自动拉起")
	autoRestart := fs.Bool("autorestart", false, "进程退出后自动重启(用户主动停止除外)")
	stopCmd := fs.String("stop-command", "", "自定义停止指令(空=默认 ^C,可通过 stdin 触发优雅退出)")
	asJSON := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)

	if *name == "" {
		fmt.Fprintln(os.Stderr, "错误: --name 为必填")
		os.Exit(1)
	}
	c := dial()
	defer c.Close()
	resp, err := c.Do(protocol.Request{
		Kind: protocol.KindUpdate, Name: *name, NewName: *newName,
		Dir: *dir, Command: *command, Autostart: *autostart, AutoRestart: *autoRestart,
		StopCommand: *stopCmd,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	emit(resp, *asJSON, "")
}

// runSimple 处理 start/stop/restart/remove/status(仅需 --name)。
// stop/restart 子命令额外支持 --force 与 --stop-command,确保停止语义完整传到 daemon。
func runSimple(kind string, args []string) {
	fs := flag.NewFlagSet(kind, flag.ExitOnError)
	name := fs.String("name", "", "实例名")
	asJSON := fs.Bool("json", false, "输出 JSON")
	var (
		force    *bool
		stopCmd  *string
		names    *string
		interval *string
		plan     string
	)
	if kind == protocol.KindStart {
		fs.StringVar(&plan, "plan", "", "使用已保存的启动编排(与 --name/--names 互斥)")
	}
	if kind == protocol.KindStart || kind == protocol.KindStop {
		names = fs.String("names", "", "批量实例名，按逗号分隔的顺序执行(与 --name 互斥)")
		interval = fs.String("interval", "", "批量操作间隔(整数秒)，空值默认90")
	}
	if kind == protocol.KindStop || kind == protocol.KindRestart {
		force = fs.Bool("force", false, "强制停止:直接 SIGKILL 进程组,跳过优雅期")
		stopCmd = fs.String("stop-command", "", "本次停止使用的指令(空=用实例配置的 stopCommand)")
	}
	_ = fs.Parse(args)

	selectors := 0
	for _, selected := range []bool{*name != "", names != nil && strings.TrimSpace(*names) != "", plan != ""} {
		if selected {
			selectors++
		}
	}
	if selectors != 1 {
		fmt.Fprintln(os.Stderr, "错误: 请只选择一种目标: --name、start/stop 的 --names 或 start 的 --plan")
		os.Exit(1)
	}
	if interval != nil && *name != "" && *interval != "" {
		fmt.Fprintln(os.Stderr, "错误: --interval 仅用于 --names 批量操作")
		os.Exit(1)
	}
	req := protocol.Request{Kind: kind, Name: *name}
	if force != nil {
		req.Force = *force
	}
	if stopCmd != nil {
		req.StopCommand = *stopCmd
	}
	if plan != "" || (names != nil && strings.TrimSpace(*names) != "") {
		var queue []string
		var delay time.Duration
		var err error
		if plan != "" {
			var p *config.StartupPlan
			p, err = config.LoadPlan(plan)
			if err == nil {
				queue = p.Names
				delay = time.Duration(p.Interval) * time.Second
			}
		} else {
			queue, err = parseBatchNames(*names)
		}
		if err == nil && (plan == "" || *interval != "") {
			delay, err = parseBatchInterval(*interval)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "错误:", err)
			os.Exit(1)
		}
		resp := runBatchRequests(req, queue, delay, func(item protocol.Request) (*protocol.Response, error) {
			if !*asJSON {
				fmt.Printf("%s %s\n", kind, item.Name)
			}
			c, err := client.Dial()
			if err != nil {
				return nil, err
			}
			defer c.Close()
			return c.Do(item)
		}, time.Sleep)
		emit(resp, *asJSON, "")
		return
	}
	c := dial()
	defer c.Close()
	resp, err := c.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	// status 人读模式下额外打印状态详情
	if kind == protocol.KindStatus && !*asJSON && resp.OK && resp.Instance != nil {
		printState(*resp.Instance)
		return
	}
	emit(resp, *asJSON, "")
}

// runPing 探活并上报【运行中 daemon】的版本(用于 CyanSSH 部署器判断 daemon 是否过期需重启)。
// --json 输出含 version 字段;旧版 daemon 不带 version,据此可判定过期。
func runPing(args []string) {
	fs := flag.NewFlagSet("ping", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)

	c := dial()
	defer c.Close()
	resp, err := c.Do(protocol.Request{Kind: protocol.KindPing})
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	emit(resp, *asJSON, resp.Message)
}

// runSelfUpdate 检查并执行自我升级(默认 Gitee，可选择 GitHub)
func runSelfUpdate(args []string) {
	fs := flag.NewFlagSet("self-update", flag.ExitOnError)
	checkOnly := fs.Bool("check", false, "只检查是否有新版本,不执行升级")
	assumeYes := fs.Bool("yes", false, "跳过交互确认,直接升级")
	asJSON := fs.Bool("json", false, "输出 JSON(隐含非交互)")
	source := fs.String("source", "", "升级来源: gitee 或 github，默认 MINIMCSM_SOURCE 或 gitee")
	_ = fs.Parse(args)

	type jsonOut struct {
		OK              bool   `json:"ok"`
		Current         string `json:"current"`
		Latest          string `json:"latest"`
		UpdateAvailable bool   `json:"updateAvailable"`
		Error           string `json:"error,omitempty"`
	}
	fail := func(err error) {
		if *asJSON {
			data, _ := json.Marshal(jsonOut{OK: false, Current: Version, Error: err.Error()})
			fmt.Println(string(data))
		} else {
			fmt.Fprintln(os.Stderr, "错误:", err)
		}
		os.Exit(1)
	}

	manifestURL, err := updater.ManifestURLForSource(*source)
	if err != nil {
		fail(err)
	}
	mf, err := updater.FetchManifest(manifestURL)
	if err != nil {
		fail(err)
	}

	cmp := updater.CompareVersion(Version, mf.Version)
	updateAvailable := cmp < 0

	if *checkOnly {
		if *asJSON {
			data, _ := json.Marshal(jsonOut{OK: true, Current: Version, Latest: mf.Version, UpdateAvailable: updateAvailable})
			fmt.Println(string(data))
			return
		}
		fmt.Printf("当前版本: %s\n最新版本: %s\n", Version, mf.Version)
		if updateAvailable {
			fmt.Println("有新版本可用。")
		} else {
			fmt.Println("已是最新版本。")
		}
		return
	}

	if !updateAvailable {
		if *asJSON {
			data, _ := json.Marshal(jsonOut{OK: true, Current: Version, Latest: mf.Version, UpdateAvailable: false})
			fmt.Println(string(data))
		} else {
			fmt.Printf("已是最新版本(%s)。\n", Version)
		}
		return
	}

	// 交互确认(--json 隐含非交互;--yes 跳过)
	if !*assumeYes && !*asJSON {
		fmt.Printf("发现新版本: %s -> %s(发布于 %s),是否升级? [y/N] ", Version, mf.Version, mf.Published)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			fmt.Println("已取消升级。")
			return
		}
	}

	// 选择当前架构的二进制
	arch := runtime.GOARCH
	entry, ok := mf.Binaries["linux-"+arch]
	if !ok {
		fail(fmt.Errorf("版本清单中没有 linux-%s 的二进制", arch))
	}

	binURL := updater.BinaryURL(manifestURL, entry.File)
	if !*asJSON {
		fmt.Printf("正在下载 %s ...\n", binURL)
	}
	tmpPath, err := updater.DownloadAndVerify(binURL, entry.SHA256)
	if err != nil {
		fail(err)
	}

	if err := updater.ReplaceSelf(tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		fail(err)
	}
	if !*asJSON {
		fmt.Println("二进制已替换,正在重启守护进程...")
	}

	updater.RestartDaemon()

	// ping 热拉起新 daemon 并验证版本
	c, derr := client.Dial()
	if derr != nil {
		fail(fmt.Errorf("升级完成,但拉起新守护进程失败: %w", derr))
	}
	defer c.Close()
	resp, derr := c.Do(protocol.Request{Kind: protocol.KindPing})
	if derr != nil {
		fail(fmt.Errorf("升级完成,但验证新守护进程失败: %w", derr))
	}
	if !resp.OK {
		fail(fmt.Errorf("升级完成,但守护进程应答异常: %s", resp.Error))
	}

	if *asJSON {
		data, _ := json.Marshal(jsonOut{OK: true, Current: Version, Latest: mf.Version, UpdateAvailable: true})
		fmt.Println(string(data))
	} else {
		fmt.Printf("升级成功,守护进程已重启: %s\n", resp.Message)
	}
}

// runList 列出所有实例
func runList(args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)

	c := dial()
	defer c.Close()
	resp, err := c.Do(protocol.Request{Kind: protocol.KindList})
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	if *asJSON {
		data, _ := json.Marshal(resp)
		fmt.Println(string(data))
		return
	}
	if !resp.OK {
		fmt.Fprintln(os.Stderr, "失败:", resp.Error)
		os.Exit(1)
	}
	if len(resp.List) == 0 {
		fmt.Println("(无实例)")
		return
	}
	fmt.Printf("%-20s %-8s %-8s %-8s %s\n", "名称", "运行", "PID", "退出码", "命令")
	for _, st := range resp.List {
		running := "否"
		if st.Running {
			running = "是"
		}
		fmt.Printf("%-20s %-8s %-8d %-8d %s\n", st.Name, running, st.PID, st.ExitCode, st.Command)
	}
}

// printState 打印单实例状态
func printState(st protocol.InstanceState) {
	running := "已停止"
	if st.Running {
		running = "运行中"
	}
	fmt.Printf("名称:     %s\n", st.Name)
	fmt.Printf("状态:     %s\n", running)
	fmt.Printf("PID:      %d\n", st.PID)
	fmt.Printf("退出码:   %d\n", st.ExitCode)
	fmt.Printf("目录:     %s\n", st.Dir)
	fmt.Printf("命令:     %s\n", st.Command)
	fmt.Printf("自动启动: %v\n", st.Autostart)
	fmt.Printf("自动重启: %v\n", st.AutoRestart)
	if st.StopCommand != "" {
		fmt.Printf("停止指令: %s\n", st.StopCommand)
	}
	if st.StartedAt != "" {
		fmt.Printf("启动时间: %s\n", st.StartedAt)
	}
	if st.CreatedAt != "" {
		fmt.Printf("创建时间: %s\n", st.CreatedAt)
	}
}

// runLogs 拉取或跟随日志
func runLogs(args []string) {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	name := fs.String("name", "", "实例名")
	tail := fs.Int("tail", 100, "返回最后 N 行")
	follow := fs.Bool("follow", false, "持续跟随")
	asJSON := fs.Bool("json", false, "输出 JSON(非 follow 模式)")
	_ = fs.Parse(args)

	if *name == "" {
		fmt.Fprintln(os.Stderr, "错误: --name 为必填")
		os.Exit(1)
	}
	c := dial()
	defer c.Close()

	if *follow {
		err := c.FollowLogs(*name, *tail, func(line string) {
			fmt.Println(line)
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "错误:", err)
			os.Exit(1)
		}
		return
	}

	resp, err := c.Do(protocol.Request{Kind: protocol.KindLogs, Name: *name, Tail: *tail})
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	if *asJSON {
		data, _ := json.Marshal(resp)
		fmt.Println(string(data))
		if !resp.OK {
			os.Exit(1)
		}
		return
	}
	if !resp.OK {
		fmt.Fprintln(os.Stderr, "失败:", resp.Error)
		os.Exit(1)
	}
	for _, l := range resp.Lines {
		fmt.Println(l)
	}
}

// runSend 向实例 stdin 写入一行命令
func runSend(args []string) {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	name := fs.String("name", "", "实例名")
	command := fs.String("command", "", "要写入 stdin 的命令")
	asJSON := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)

	if *name == "" || *command == "" {
		fmt.Fprintln(os.Stderr, "错误: --name / --command 均为必填")
		os.Exit(1)
	}
	c := dial()
	defer c.Close()
	resp, err := c.Do(protocol.Request{Kind: protocol.KindSend, Name: *name, Command: *command})
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	emit(resp, *asJSON, "")
}
