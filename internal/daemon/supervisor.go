/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: 进程监管核心——启停/重启子进程、独立会话、环形日志缓冲、stdin 转发、follow 订阅
 */

//go:build linux

package daemon

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/cyanssh/minimcsm/internal/config"
	"github.com/cyanssh/minimcsm/internal/protocol"
)

// ringSize 每个实例内存中保留的最近日志行数
const ringSize = 1000

// stopTimeout SIGTERM 后等待进程自行退出的时间，超时则 SIGKILL
const stopTimeout = 5 * time.Second

// managedProc 描述一个正在被监管(可能未运行)的进程实例
type managedProc struct {
	mu sync.Mutex

	name string

	cmd   *exec.Cmd      // 当前进程(未运行为 nil)
	stdin io.WriteCloser // 子进程标准输入管道

	running   bool
	pid       int
	exitCode  int
	startedAt time.Time

	// 环形缓冲区:保留最近 ringSize 行日志
	ring    []string
	ringPos int
	ringLen int

	// follow 订阅者:每个订阅者一个带缓冲的 channel
	subs map[chan string]struct{}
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
func (s *Supervisor) Create(name, dir, command string, autostart bool) error {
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
		Name:      name,
		Dir:       dir,
		Command:   command,
		Autostart: autostart,
	}
	return s.store.Add(inst)
}

// Update 更新实例配置(可选重命名)。
// dir/command/autostart 为编辑后的完整新值,只更新存储的配置,下次 start 时生效,不动当前运行的进程。
// 重命名(newName 非空且 != name)要求实例已停止;若正在运行则返回错误。
func (s *Supervisor) Update(name, newName, dir, command string, autostart bool) error {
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
	if err := s.store.Update(name, newName, dir, command, autostart); err != nil {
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
	_ = s.Stop(name) // 停止失败(如本就未运行)忽略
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
	// 关键(MCSM 父进程模型,对齐 general_start.ts 的 detached:false):
	// 用 Setpgid 让子进程成为【独立进程组】首进程(pgid==pid),便于 kill(-pid) 结束整棵进程树;
	// 但【不】用 Setsid——子进程保持与守护进程同一会话,生命周期绑定守护进程:
	//   * 守护进程由 systemd 托管时,restart/stop 通过 cgroup 一并回收全部子进程,
	//     重启后由 StartAutostart 重新拉起 autostart 实例,运行态始终等于内存(无孤儿/无重复)。
	//   * 守护进程自身已脱离 SSH 会话(systemd 托管或 spawnDaemon 时均 Setsid),
	//     子进程骑在守护进程上,故 SSH 登出不波及实例,无需在子进程再 Setsid。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("创建 stdin 管道失败: %w", err)
	}
	// 合并 stdout+stderr 到一个 pipe
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("创建 stdout 管道失败: %w", err)
	}
	cmd.Stderr = cmd.Stdout // 复用同一写端,合并两路输出

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动实例 %q 失败: %w", name, err)
	}

	p.cmd = cmd
	p.stdin = stdin
	p.running = true
	p.pid = cmd.Process.Pid
	p.exitCode = 0
	p.startedAt = time.Now()

	// 打开(追加)磁盘日志文件
	logPath := filepath.Join(config.LogDir(), name+".log")
	logFile, _ := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)

	// 读日志 goroutine:逐行 ①写磁盘 ②入环形缓冲 ③广播
	go s.pump(p, stdout, logFile)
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
	// 清理运行态引用
	if p.stdin != nil {
		_ = p.stdin.Close()
		p.stdin = nil
	}
	p.cmd = nil
	p.mu.Unlock()
	if logFile != nil {
		_ = logFile.Close()
	}
}

// Stop 停止实例:向进程组发 SIGTERM,超时未退再 SIGKILL
func (s *Supervisor) Stop(name string) error {
	p := s.proc(name)
	p.mu.Lock()
	if !p.running || p.cmd == nil || p.cmd.Process == nil {
		p.mu.Unlock()
		return fmt.Errorf("实例 %q 未在运行", name)
	}
	pid := p.pid
	p.mu.Unlock()

	// Setsid 后子进程 PGID == PID,向 -pid 发信号即作用于整个进程组
	_ = syscall.Kill(-pid, syscall.SIGTERM)

	// 轮询等待退出
	deadline := time.Now().Add(stopTimeout)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		running := p.running
		p.mu.Unlock()
		if !running {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	// 超时:强杀整个进程组
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	return nil
}

// Restart 重启实例
func (s *Supervisor) Restart(name string) error {
	if _, ok := s.store.Get(name); !ok {
		return fmt.Errorf("实例 %q 不存在", name)
	}
	_ = s.Stop(name)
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
		Name:      inst.Name,
		Dir:       inst.Dir,
		Command:   inst.Command,
		Autostart: inst.Autostart,
		CreatedAt: inst.CreatedAt,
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
			_ = s.Stop(st.Name)
		}
	}
}
