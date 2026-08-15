//go:build linux

/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: 进程监管核心——启停/重启子进程、独立会话、环形日志缓冲、stdin 转发、follow 订阅
 */

package daemon

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cyanssh/minimcsm/internal/config"
	"github.com/cyanssh/minimcsm/internal/protocol"
)

// ringSize 每个实例内存中保留的最近日志行数
const ringSize = 1000

// 停止流程各阶段超时(配合 done channel 同步 reap 完成清理)。
// 总最长阻塞约 stopCmdTimeout + stopTimeout + sigkillWait = 12s。
const (
	stopTimeout    = 5 * time.Second // SIGTERM 后等待进程自行退出的时间
	stopCmdTimeout = 5 * time.Second // StopCommand(stdin) 等待
	sigkillWait    = 2 * time.Second // SIGKILL 后最多等 reap 完成的时间
)

// 自动重启 crash-loop 保护:滑动窗口内自动重启次数超过阈值则暂停自动重启,
// 避免"启动即崩"的进程被无限疯狂拉起拖垮机器。用户手动 start/restart 不受此限。
const (
	restartWindow   = 60 * time.Second // 统计窗口
	restartMaxInWin = 5                // 窗口内最多自动重启次数
	restartDelay    = 1 * time.Second  // 每次自动重启前的短暂延迟(给端口释放等留时间)
)

// readChildrenFromProc 读 /proc/<pid>/task/<pid>/children 拿直接子进程 PID 列表。
// 该文件由内核维护,无需 ptrace;同用户可读(daemon 与被监管进程同 uid)。
// 进程已退出或权限不足时返回 nil(调用方应回退到仅杀进程组)。
func readChildrenFromProc(pid int) []int {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", pid, pid))
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(data))
	out := make([]int, 0, len(fields))
	for _, f := range fields {
		if n, e := strconv.Atoi(f); e == nil {
			out = append(out, n)
		}
	}
	return out
}

// descendantPIDs 递归收集 pid 的全部后代 PID(含 pid 自身),BFS 防重复。
// 解决"sh -c 包裹 + 子进程 setsid/脱离进程组"导致孙子进程逃逸问题。
func descendantPIDs(pid int) []int {
	if pid <= 0 {
		return nil
	}
	seen := map[int]bool{pid: true}
	queue := []int{pid}
	out := []int{pid}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, c := range readChildrenFromProc(cur) {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
				queue = append(queue, c)
			}
		}
	}
	return out
}

// alivePIDs 过滤掉已退出(ESRCH)的 PID,只返回仍存活者(用 signal 0 探测,不真发信号)。
func alivePIDs(pids []int) []int {
	out := make([]int, 0, len(pids))
	for _, p := range pids {
		if err := syscall.Kill(p, syscall.Signal(0)); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// managedProc 描述一个正在被监管(可能未运行)的进程实例
type managedProc struct {
	mu sync.Mutex

	name string

	cmd   *exec.Cmd      // 当前进程(未运行为 nil)
	stdin io.WriteCloser // 子进程标准输入(PTY 模式=ptmx,pipe 模式=stdin pipe)
	ptmx  *os.File       // PTY master(仅 PTY 模式非 nil);pipe 回退模式为 nil

	running   bool
	pid       int
	exitCode  int
	startedAt time.Time

	// done 在 reap 完成 cmd.Wait() 后关闭,Stop 等待其关闭以保证返回时
	// reap 已清理运行态(running=false / stdin 已 close / cmd 已 nil)。
	// 每次 Start 重新 make(避免重用已关闭的 channel)。
	done chan struct{}

	// userStopping 标记"本次退出是用户主动触发的"(Stop/Restart/Remove/StopAll 在杀进程前置位)。
	// reap 据此决定是否自动重启:仅当【非】用户主动停止时才可能自动重启。
	userStopping bool
	// restartHistory 最近若干次【自动】重启的时间戳,用于 crash-loop 保护(见 reap)。
	restartHistory []time.Time

	// 环形缓冲区:保留最近 ringSize 行日志
	ring    []string
	ringPos int
	ringLen int

	// follow 订阅者:每个订阅者一个带缓冲的 channel
	subs map[chan string]struct{}
}

// childEnv 为子进程构造环境变量:在继承 daemon 环境的基础上,
// 确保 locale 为 UTF-8。根因:systemd --user / 精简 shell 下 LANG 常为空或 C,
// 导致 JVM 的 sun.jnu.encoding / file.encoding 退化成 ASCII,输出中文时
// 【在 JVM 内部就被替换成 '?'】——字节到达管道前已损坏,下游再正确也无法还原。
// 策略:若现有 locale(LC_ALL > LC_CTYPE > LANG 优先级)已含 "UTF-8"/"utf8" 则原样保留
// (尊重用户显式设置,如 zh_CN.UTF-8);否则强制注入 LC_ALL=C.UTF-8 兜底。
func childEnv() []string {
	env := os.Environ()

	lower := func(key string) string {
		for _, kv := range env {
			if i := strings.IndexByte(kv, '='); i >= 0 && kv[:i] == key {
				return strings.ToLower(kv[i+1:])
			}
		}
		return ""
	}
	hasUTF8 := func(v string) bool {
		return strings.Contains(v, "utf-8") || strings.Contains(v, "utf8")
	}

	// 有效 locale:LC_ALL 覆盖一切,其次 LC_CTYPE,最后 LANG
	if hasUTF8(lower("LC_ALL")) || hasUTF8(lower("LC_CTYPE")) || hasUTF8(lower("LANG")) {
		return env // 已是 UTF-8,不动
	}
	// 兜底:强制 UTF-8。C.UTF-8 现代 glibc/musl 均内置,无需 locale-gen。
	return append(env, "LC_ALL=C.UTF-8")
}

func newManagedProc(name string) *managedProc {
	return &managedProc{
		name: name,
		ring: make([]string, ringSize),
		subs: make(map[chan string]struct{}),
	}
}

// appendLine 写入一行到环形缓冲并广播给所有订阅者(持锁)
func (m *managedProc) appendLine(line string) {
	m.mu.Lock()
	m.ring[m.ringPos] = line
	m.ringPos = (m.ringPos + 1) % ringSize
	if m.ringLen < ringSize {
		m.ringLen++
	}
	// 广播(非阻塞:订阅者缓冲满则丢弃该行，避免拖垮读取 goroutine)
	for ch := range m.subs {
		select {
		case ch <- line:
		default:
		}
	}
	m.mu.Unlock()
}

// tail 返回环形缓冲最后 n 行(持锁)
func (m *managedProc) tail(n int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n <= 0 || n > m.ringLen {
		n = m.ringLen
	}
	out := make([]string, 0, n)
	// 起始位置:最新写入位置往回数 n 行
	start := (m.ringPos - n + ringSize) % ringSize
	for i := 0; i < n; i++ {
		out = append(out, m.ring[(start+i)%ringSize])
	}
	return out
}

// Supervisor 是进程监管器,持有配置存储与所有被管理进程
type Supervisor struct {
	store *config.Store

	mu    sync.Mutex
	procs map[string]*managedProc
}

// NewSupervisor 创建监管器
func NewSupervisor(store *config.Store) *Supervisor {
	return &Supervisor{
		store: store,
		procs: make(map[string]*managedProc),
	}
}

// proc 取(或惰性创建)指定名称的 managedProc(持 Supervisor 锁)
func (s *Supervisor) proc(name string) *managedProc {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.procs[name]
	if !ok {
		p = newManagedProc(name)
		s.procs[name] = p
	}
	return p
}

// Create 创建实例(仅登记配置,不启动)
func (s *Supervisor) Create(name, dir, command string, autostart, autoRestart bool, stopCommand string) error {
	if err := config.ValidateName(name); err != nil {
		return err
	}
	if command == "" {
		return fmt.Errorf("启动命令不能为空")
	}
	if dir == "" {
		return fmt.Errorf("工作目录不能为空")
	}
	inst := &config.Instance{
		Name:        name,
		Dir:         dir,
		Command:     command,
		Autostart:   autostart,
		AutoRestart: autoRestart,
		StopCommand: stopCommand,
	}
	return s.store.Add(inst)
}

// Update 更新实例配置(可选重命名)。
// dir/command/autostart/autoRestart/stopCommand 为编辑后的完整新值,只更新存储的配置,下次 start 时生效,不动当前运行的进程。
// 重命名(newName 非空且 != name)要求实例已停止;若正在运行则返回错误。
func (s *Supervisor) Update(name, newName, dir, command string, autostart, autoRestart bool, stopCommand string) error {
	if _, ok := s.store.Get(name); !ok {
		return fmt.Errorf("实例 %q 不存在", name)
	}

	rename := newName != "" && newName != name

	// 判断该实例是否正在运行
	s.mu.Lock()
	p := s.procs[name]
	running := false
	if p != nil {
		p.mu.Lock()
		running = p.running
		p.mu.Unlock()
	}

	// 重命名要求实例已停止
	if rename && running {
		s.mu.Unlock()
		return fmt.Errorf("重命名需先停止实例")
	}

	// 先落库(仍持 Supervisor 锁,保证与 procs map 迁移的原子性)
	if err := s.store.Update(name, newName, dir, command, autostart, autoRestart, stopCommand); err != nil {
		s.mu.Unlock()
		return err
	}

	// 重命名成功后,把内存里已停止的 managedProc 记录也迁移到新 key,避免悬挂
	if rename && p != nil {
		delete(s.procs, name)
		p.name = newName
		s.procs[newName] = p
	}
	s.mu.Unlock()

	return nil
}

// Remove 删除实例(先停止再删配置)
func (s *Supervisor) Remove(name string) error {
	if _, ok := s.store.Get(name); !ok {
		return fmt.Errorf("实例 %q 不存在", name)
	}
	_ = s.Stop(name, false, "") // 优雅停止;失败(如本就未运行)忽略
	s.mu.Lock()
	delete(s.procs, name)
	s.mu.Unlock()
	return s.store.Remove(name)
}

// Start 启动实例:sh -c <command>,独立会话,合并 stdout+stderr
func (s *Supervisor) Start(name string) error {
	inst, ok := s.store.Get(name)
	if !ok {
		return fmt.Errorf("实例 %q 不存在", name)
	}
	p := s.proc(name)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		return fmt.Errorf("实例 %q 已在运行(PID %d)", name, p.pid)
	}

	// 通过 sh -c 执行命令;command 作为独立参数传入,不做字符串拼接,name/dir 不进 shell
	cmd := exec.Command("sh", "-c", inst.Command)
	cmd.Dir = inst.Dir
	// 注入 UTF-8 locale,避免 JVM 等在 LANG 缺失时把中文输出成 '?'(详见 childEnv)。
	cmd.Env = childEnv()

	var (
		reader io.ReadCloser  // 供 pump 读取的合并输出
		writer io.WriteCloser // 供 SendCommand 写入的子进程 stdin
		ptmx   *os.File       // PTY master(PTY 模式非 nil)
	)

	// 优先 PTY 模型:给子进程真终端,使 isatty() 为真 → 程序输出 ANSI 颜色(如 MC 服务端 jansi)。
	// TERM 让程序知道终端类型;窗口尺寸固定 40x120(只读控制台,程序据此决定换行/进度条宽度)。
	if pm, pts, err := openPTY(); err == nil {
		setWinsize(pm, 40, 120)
		// 子进程 stdin/stdout/stderr 全接 pts;Setsid+Setctty 使 pts 成为其控制终端。
		// 生命周期:daemon 持有 ptmx,daemon 死亡 → ptmx 关闭 → 前台进程组收 SIGHUP 自动终止,
		// 天然实现"绑定守护进程"(比 pipe 模型的 Setpgid 更强);Setctty 后 pgid==pid,kill(-pid) 仍杀整树。
		cmd.Stdin = pts
		cmd.Stdout = pts
		cmd.Stderr = pts
		cmd.Env = append(cmd.Env, "TERM=xterm-256color")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
		if err := cmd.Start(); err != nil {
			_ = pm.Close()
			_ = pts.Close()
			return fmt.Errorf("启动实例 %q(PTY)失败: %w", name, err)
		}
		_ = pts.Close() // 父进程不需要 slave;子进程已持有其副本
		reader = pm
		writer = pm
		ptmx = pm
	} else {
		// PTY 分配失败 → 回退 pipe 模型(功能完整,仅无颜色)。
		// 此路径沿用 Setpgid(独立进程组、同会话、绑定守护进程),kill(-pid) 杀整树。
		fmt.Fprintf(os.Stderr, "[minimcsm] 实例 %q PTY 分配失败,回退管道模式(无颜色): %v\n", name, err)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		stdin, e := cmd.StdinPipe()
		if e != nil {
			return fmt.Errorf("创建 stdin 管道失败: %w", e)
		}
		stdout, e := cmd.StdoutPipe()
		if e != nil {
			return fmt.Errorf("创建 stdout 管道失败: %w", e)
		}
		cmd.Stderr = cmd.Stdout // 合并两路输出
		if e := cmd.Start(); e != nil {
			return fmt.Errorf("启动实例 %q 失败: %w", name, e)
		}
		reader = stdout
		writer = stdin
	}

	p.cmd = cmd
	p.stdin = writer
	p.ptmx = ptmx
	p.running = true
	p.pid = cmd.Process.Pid
	p.exitCode = 0
	p.startedAt = time.Now()
	// 新一轮运行开始:清除"用户主动停止"标记,下一次退出的性质由本轮实际情况决定。
	p.userStopping = false
	// 本轮运行的 reap 完成信号:Stop 等此 channel 关闭以保证返回时 running=false。
	// 每次 Start 都重新 make,避免重用上次已关闭的 channel 导致 panic。
	p.done = make(chan struct{})

	// 打开(追加)磁盘日志文件
	logPath := filepath.Join(config.LogDir(), name+".log")
	logFile, _ := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)

	// 读日志 goroutine:逐行 ①写磁盘 ②入环形缓冲 ③广播
	go s.pump(p, reader, logFile)
	// 回收 goroutine:等待进程退出,记录退出码
	go s.reap(p, cmd, logFile)

	return nil
}

// pump 逐行读取子进程合并输出
func (s *Supervisor) pump(p *managedProc, r io.ReadCloser, logFile *os.File) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024) // 支持较长的单行
	for scanner.Scan() {
		line := scanner.Text()
		if logFile != nil {
			_, _ = logFile.WriteString(line + "\n")
		}
		p.appendLine(line)
	}
}

// reap 等待进程退出并回收状态
func (s *Supervisor) reap(p *managedProc, cmd *exec.Cmd, logFile *os.File) {
	err := cmd.Wait()
	p.mu.Lock()
	p.running = false
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			p.exitCode = exitErr.ExitCode()
		} else {
			p.exitCode = -1
		}
	} else {
		p.exitCode = 0
	}
	// 清理运行态引用(PTY 模式 stdin 与 ptmx 同一 *os.File,关一次即可)
	if p.stdin != nil {
		_ = p.stdin.Close()
		p.stdin = nil
	}
	p.ptmx = nil
	p.cmd = nil
	userStopped := p.userStopping
	done := p.done
	p.mu.Unlock()
	if logFile != nil {
		_ = logFile.Close()
	}

	// 通知 Stop 等待者:reap 已清理完毕(running=false / stdin 已 close / cmd 已 nil)。
	// 必须放在自动重启决策之前:即便后面选择自动重启,本轮"已退"的事实已成立。
	if done != nil {
		close(done)
	}

	// ===== 自动重启决策 =====
	// 用户主动停止(Stop/Restart/Remove/StopAll)→ 绝不自动重启。
	if userStopped {
		return
	}
	// 实例可能已被删除:查配置,不存在则不重启。
	inst, ok := s.store.Get(p.name)
	if !ok || !inst.AutoRestart {
		return
	}
	// crash-loop 保护:滑动窗口内自动重启次数超限则暂停,防止"启动即崩"疯狂拉起。
	now := time.Now()
	p.mu.Lock()
	// 剔除窗口外的旧记录
	kept := p.restartHistory[:0]
	for _, t := range p.restartHistory {
		if now.Sub(t) < restartWindow {
			kept = append(kept, t)
		}
	}
	p.restartHistory = kept
	if len(p.restartHistory) >= restartMaxInWin {
		p.mu.Unlock()
		fmt.Fprintf(os.Stderr, "[minimcsm] 实例 %q 在 %s 内自动重启超过 %d 次,疑似崩溃循环,已暂停自动重启(手动 start 可恢复)\n",
			p.name, restartWindow, restartMaxInWin)
		p.appendLine(fmt.Sprintf("[minimcsm] 自动重启过于频繁(疑似崩溃循环),已暂停。手动启动可恢复。"))
		return
	}
	p.restartHistory = append(p.restartHistory, now)
	p.mu.Unlock()

	// 延迟后重启(给端口/文件锁释放留时间);再次确认未被用户抢先停止/删除。
	time.Sleep(restartDelay)
	if _, ok := s.store.Get(p.name); !ok {
		return
	}
	p.mu.Lock()
	stillStopping := p.userStopping
	running := p.running
	p.mu.Unlock()
	if stillStopping || running {
		return // 期间用户已介入或已被重新拉起
	}
	p.appendLine("[minimcsm] 进程退出,自动重启中...")
	if err := s.Start(p.name); err != nil {
		fmt.Fprintf(os.Stderr, "[minimcsm] 实例 %q 自动重启失败: %v\n", p.name, err)
		p.appendLine(fmt.Sprintf("[minimcsm] 自动重启失败: %v", err))
	}
}

// Stop 停止实例。force=true 直接 SIGKILL 进程组跳过优雅期;
// force=false 时按 stopCmdTimeout → SIGTERM(stopTimeout) → 递归 SIGKILL 后代(sigkillWait) 的顺序优雅停止。
// 关键:不再轮询 p.running,而是等 reap 关闭 done channel,保证返回时 reap 已清理完毕。
// stopCommand:空=默认 ^C(\x03)发到 stdin,否则发送 stopCommand+"\n";非 stop 路径忽略。
func (s *Supervisor) Stop(name string, force bool, stopCommand string) error {
	p := s.proc(name)
	p.mu.Lock()
	if !p.running || p.cmd == nil || p.cmd.Process == nil {
		p.mu.Unlock()
		return fmt.Errorf("实例 %q 未在运行", name)
	}
	// 标记本次退出为"用户主动停止",reap 据此【不】自动重启(否则停止按钮会被自动拉起架空)。
	// Restart/Remove/StopAll 均经本函数,故一并继承该保护。
	p.userStopping = true
	pid := p.pid
	// 若已 done channel 存在(本轮运行中),取一份供后续等待;Start 已 make。
	done := p.done
	p.mu.Unlock()

	// 默认 StopCommand:发 ^C(单字节)到子进程 stdin。
	// 否则把用户配置的 stopCommand+"\n" 一并写入。
	if stopCommand == "" {
		stopCommand = "\x03"
	}
	// 注意:仅 force=false 时才尝试发 stdin 优雅提示;force=true 用户已放弃清理。
	if !force {
		p.mu.Lock()
		if p.running && p.stdin != nil {
			if stopCommand == "\x03" {
				_, _ = p.stdin.Write([]byte("\x03"))
			} else {
				_, _ = io.WriteString(p.stdin, stopCommand+"\n")
			}
		}
		p.mu.Unlock()

		// 等待 StopCommand 生效(应用进程收到输入并自行退出)
		if !waitDone(done, stopCmdTimeout) {
			// StopCommand 未在 stopCmdTimeout 内让进程退出 → 升级到 SIGTERM 进程组
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			// 等待 SIGTERM 生效
			if !waitDone(done, stopTimeout) {
				// 仍然未退出 → 递归 SIGKILL 全部后代(解决 sh 包裹下孙子逃逸)
				killDescendants(pid)
				if !waitDone(done, sigkillWait) {
					return fmt.Errorf("实例 %q 停止超时(reap 未在 %s 内完成)", name, sigkillWait)
				}
			}
		}
	} else {
		// force=true:跳过 StopCommand/SIGTERM,直接杀进程组(Setsid/Setpgid 下 PGID==PID)。
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		if !waitDone(done, sigkillWait) {
			return fmt.Errorf("实例 %q 强制停止超时(reap 未在 %s 内完成)", name, sigkillWait)
		}
	}

	return nil
}

// waitDone 等 done channel 关闭或超时。返回 true 表示 reap 已完成,无需超时错误。
func waitDone(done <-chan struct{}, timeout time.Duration) bool {
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// killDescendants 递归 SIGKILL pid 的全部后代(包括自身,且只对仍存活的进程发信号)。
// 用于 Stop 优雅超时后的兜底清理:sh -c 包裹下 sh 可能已退出但其孙子(setsid)仍存活的场景。
func killDescendants(pid int) {
	alive := alivePIDs(descendantPIDs(pid))
	for _, p := range alive {
		_ = syscall.Kill(p, syscall.SIGKILL)
	}
}

// Restart 重启实例
func (s *Supervisor) Restart(name string) error {
	if _, ok := s.store.Get(name); !ok {
		return fmt.Errorf("实例 %q 不存在", name)
	}
	_ = s.Stop(name, false, "") // 优雅停止,使用默认 ^C
	// 稍等确保回收 goroutine 已把 running 置回 false
	for i := 0; i < 20; i++ {
		p := s.proc(name)
		p.mu.Lock()
		running := p.running
		p.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return s.Start(name)
}

// SendCommand 向实例 stdin 写入一行
func (s *Supervisor) SendCommand(name, line string) error {
	p := s.proc(name)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running || p.stdin == nil {
		return fmt.Errorf("实例 %q 未在运行,无法发送命令", name)
	}
	_, err := io.WriteString(p.stdin, line+"\n")
	return err
}

// stateOf 组装某实例的 InstanceState(inst 为持久化配置)
func (s *Supervisor) stateOf(inst *config.Instance) protocol.InstanceState {
	st := protocol.InstanceState{
		Name:        inst.Name,
		Dir:         inst.Dir,
		Command:     inst.Command,
		Autostart:   inst.Autostart,
		AutoRestart: inst.AutoRestart,
		StopCommand: inst.StopCommand,
		CreatedAt:   inst.CreatedAt,
	}
	s.mu.Lock()
	p := s.procs[inst.Name]
	s.mu.Unlock()
	if p != nil {
		p.mu.Lock()
		st.Running = p.running
		st.PID = p.pid
		st.ExitCode = p.exitCode
		if p.running && !p.startedAt.IsZero() {
			st.StartedAt = p.startedAt.Format(time.RFC3339)
		}
		p.mu.Unlock()
	}
	return st
}

// Status 查询单个实例状态
func (s *Supervisor) Status(name string) (protocol.InstanceState, error) {
	inst, ok := s.store.Get(name)
	if !ok {
		return protocol.InstanceState{}, fmt.Errorf("实例 %q 不存在", name)
	}
	return s.stateOf(inst), nil
}

// List 列出所有实例状态
func (s *Supervisor) List() []protocol.InstanceState {
	// 每次列表前重读磁盘配置，使用户手改 instances.json 后管理端刷新能立即生效。
	// 失败(如文件损坏)时忽略，继续用内存缓存，保证列表不因偶发读错而报错。
	_ = s.store.Reload()
	insts := s.store.All()
	out := make([]protocol.InstanceState, 0, len(insts))
	for _, inst := range insts {
		out = append(out, s.stateOf(inst))
	}
	return out
}

// LogsTail 返回环形缓冲最后 n 行
func (s *Supervisor) LogsTail(name string, n int) ([]string, error) {
	if _, ok := s.store.Get(name); !ok {
		return nil, fmt.Errorf("实例 %q 不存在", name)
	}
	p := s.proc(name)
	return p.tail(n), nil
}

// Subscribe 订阅实例的实时日志(follow),返回一个接收 channel
func (s *Supervisor) Subscribe(name string) (chan string, error) {
	if _, ok := s.store.Get(name); !ok {
		return nil, fmt.Errorf("实例 %q 不存在", name)
	}
	p := s.proc(name)
	ch := make(chan string, 256)
	p.mu.Lock()
	p.subs[ch] = struct{}{}
	p.mu.Unlock()
	return ch, nil
}

// Unsubscribe 取消订阅并关闭 channel
func (s *Supervisor) Unsubscribe(name string, ch chan string) {
	p := s.proc(name)
	p.mu.Lock()
	if _, ok := p.subs[ch]; ok {
		delete(p.subs, ch)
		close(ch)
	}
	p.mu.Unlock()
}

// StartAutostart 拉起所有 Autostart=true 的实例
func (s *Supervisor) StartAutostart() {
	for _, inst := range s.store.All() {
		if inst.Autostart {
			if err := s.Start(inst.Name); err != nil {
				fmt.Fprintf(os.Stderr, "[minimcsm] 自动启动实例 %q 失败: %v\n", inst.Name, err)
			}
		}
	}
}

// StopAll 守护进程退出前停止所有运行中的实例(优雅退出用)
func (s *Supervisor) StopAll() {
	for _, st := range s.List() {
		if st.Running {
			_ = s.Stop(st.Name, false, "")
		}
	}
}
