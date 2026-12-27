/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: CLI 与守护进程之间的 Unix socket 通信协议(换行分隔 JSON)
 */
package protocol

// ProtocolVersion 协议版本，客户端/守护进程握手时可校验
const ProtocolVersion = 1

// Version 是 minimcsm 的构建版本(单一真相源)。CLI、daemon、ping 上报都引用它。
// 升级功能时改这里；CyanSSH 部署器的期望版本需与之保持一致。
// 1.0.3: 子进程模型由 Setsid(独立会话)改为 Setpgid(独立进程组、绑定守护进程生命周期),
//
//	对齐 MCSM 父进程逻辑(detached:false),消除守护进程重启后的孤儿/重复进程。
//
// 1.0.4: 修复 logs --follow 帧顺序 bug——handleFollow 必须先发 Response{OK} 再补 tail,
//
//	否则 client 把首条 LogLine 误当 Response、返回空错误,导致控制台 WS 秒断。
//
// 1.0.5: 给子进程注入 UTF-8 locale(childEnv),修复 systemd --user 下 LANG 缺失导致
//
//	JVM 把中文输出成 '?' 的问题。
//
// 1.1.0: PTY 子进程模型(二期)。子进程 stdin/stdout/stderr 接入伪终端 pts,isatty()=真,
//
//	程序(MC 服务端 jansi 等)输出 ANSI 颜色码,前端 xterm 渲染彩色控制台。
//	PTY 分配失败自动回退管道模型(功能完整、仅无颜色)。依赖 golang.org/x/sys。
//
// 1.2.0: 自动重启(AutoRestart)。进程退出后自动拉起;用户主动 停止/重启/删除 除外。
//
//	含 crash-loop 保护(60s 内超限则暂停自动重启)。
//
// 1.3.0: Stop 增加 force/stopCommand 参数。force=true 跳过优雅期直接 SIGKILL 进程组,
//
//	stopCommand 为空时默认发 ^C 到 stdin(可由 instance.StopCommand 字段配置覆盖)。
//	优雅停止超时后通过 /proc/<pid>/task/<pid>/children 递归 SIGKILL 全部后代,
//	解决 sh -c 包裹下孙子进程逃逸问题。
//
// 1.3.1: 新增 self-update 子命令(internal/updater)——从 Gitee 开源仓库拉取版本清单,
//
//	sha256 校验后原子替换二进制并自动重启 daemon,实现免 SSH 的自我升级通道。
//
// 1.3.2: 批量 start/stop 支持自定义固定间隔，空值默认 90 秒；不预查运行状态。
// 1.3.3: 持久化启动编排，按保存顺序批量开服；安装和自我升级支持 GitHub 可选来源。
var Version = "1.3.3"

// 请求类型
const (
	KindPing    = "ping"    // 探活
	KindList    = "list"    // 列出所有实例
	KindCreate  = "create"  // 创建实例(不自动启动)
	KindRemove  = "remove"  // 删除实例(先停止)
	KindStart   = "start"   // 启动实例
	KindStop    = "stop"    // 停止实例
	KindRestart = "restart" // 重启实例
	KindUpdate  = "update"  // 编辑/更新实例配置
	KindStatus  = "status"  // 查询单个实例状态
	KindLogs    = "logs"    // 拉取/跟随日志
	KindSend    = "send"    // 向实例 stdin 写入一行命令
)

// Request 是 CLI 发给守护进程的一条请求(单行 JSON)
type Request struct {
	Kind      string `json:"kind"`
	Name      string `json:"name,omitempty"`
	NewName   string `json:"newName,omitempty"` // update: 新实例名(非空表示重命名)
	Dir       string `json:"dir,omitempty"`     // create: 工作目录
	Command   string `json:"command,omitempty"` // create: 启动命令行;send: 要写入 stdin 的命令
	Autostart bool   `json:"autostart,omitempty"`
	// AutoRestart 无 omitempty:false 也必须显式传输,否则 update 关闭该开关时会因字段被省略而无法生效。
	AutoRestart bool   `json:"autoRestart"`
	StopCommand string `json:"stopCommand,omitempty"` // stop/create/update: 自定义停止指令(覆盖 instance.StopCommand)
	Force       bool   `json:"force,omitempty"`       // stop:true=强制(SIGKILL 跳过优雅期)
	Tail        int    `json:"tail,omitempty"`        // logs: 返回最后 N 行
	Follow      bool   `json:"follow,omitempty"`      // logs: 是否持续跟随
}

// InstanceState 描述一个被管理实例的运行状态
type InstanceState struct {
	Name        string `json:"name"`
	Dir         string `json:"dir"`
	Command     string `json:"command"`
	Autostart   bool   `json:"autostart"`
	AutoRestart bool   `json:"autoRestart"`
	StopCommand string `json:"stopCommand,omitempty"`
	Running     bool   `json:"running"`
	PID         int    `json:"pid"`
	ExitCode    int    `json:"exitCode"`
	StartedAt   string `json:"startedAt,omitempty"`
	CreatedAt   string `json:"createdAt,omitempty"`
}

// Response 是守护进程对一条请求的应答(单行 JSON)
// 对于 logs --follow：先发一条 Response{OK:true}，随后持续发送 LogLine，直到连接关闭。
type Response struct {
	OK       bool            `json:"ok"`
	Error    string          `json:"error,omitempty"`
	Message  string          `json:"message,omitempty"`
	Instance *InstanceState  `json:"instance,omitempty"`
	List     []InstanceState `json:"list,omitempty"`
	Lines    []string        `json:"lines,omitempty"`   // logs 非跟随模式：一次性返回的历史行
	Version  string          `json:"version,omitempty"` // ping 响应携带 daemon 的运行版本(旧版 daemon 不带此字段,可据此判定过期)
	Results  []BatchResult   `json:"results,omitempty"` // CLI 批量操作逐项结果
}

// BatchResult 描述一次批量操作中单个实例的结果。
type BatchResult struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
}

// LogLine 是 logs --follow 模式下持续推送的单行日志
type LogLine struct {
	Line string `json:"line"`
}
