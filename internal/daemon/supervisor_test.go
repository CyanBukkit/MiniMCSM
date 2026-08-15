//go:build linux

/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 项目内部 daemon 单元测试:Stop 流程同步 / 强制停止 / 递归杀子进程 / 自定义 StopCommand。
 * 仅在 linux 跑(PTY + syscall.Kill + /proc)。
 */

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cyanssh/minimcsm/internal/config"
)

// newTestSupervisor 在临时目录创建 Store + Supervisor;调用方负责清理(t.TempDir 自动)。
func newTestSupervisor(t *testing.T) (*Supervisor, *config.Store) {
	t.Helper()
	tmp := t.TempDir()
	// 通过 XDG_CONFIG_HOME 让 config.BaseDir() 指向临时目录
	t.Setenv("XDG_CONFIG_HOME", tmp)
	store, err := config.NewStore()
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	return NewSupervisor(store), store
}

// waitAlive 探测 pid 是否存活;timeout 内每 50ms 轮询。
// 返回首次观察到 alive=true 的时间(用于超时测试)。
func waitAlive(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, syscall.Signal(0)); err == nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// sleepCmd 返回 sleep N 的命令字符串(supervisor 用 sh -c 执行)。
func sleepCmd(secs int) string {
	return "sleep " + strconv.Itoa(secs)
}

// TestStopWaitsForReap:Stop 后 done channel 应已关闭,且 running==false。
func TestStopWaitsForReap(t *testing.T) {
	sup, _ := newTestSupervisor(t)
	const name = "reap-test"
	if err := sup.Create(name, t.TempDir(), sleepCmd(30), false, false, ""); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if err := sup.Start(name); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	p := sup.proc(name)
	if !p.running {
		t.Fatal("实例应处于运行态")
	}
	done := p.done
	if done == nil {
		t.Fatal("Start 后 p.done 必须非 nil")
	}

	if err := sup.Stop(name, false, ""); err != nil {
		t.Fatalf("Stop 失败: %v", err)
	}

	// done 必须已关闭(Stop 内部 waitDone 等的就是它)
	select {
	case <-done:
		// ok
	default:
		t.Fatal("Stop 返回后 done channel 未关闭(reap 未同步)")
	}
	p.mu.Lock()
	running := p.running
	p.mu.Unlock()
	if running {
		t.Fatal("Stop 返回后 p.running 仍为 true")
	}
}

// TestForceStopBypassesGrace:force=true 应在 <500ms 内返回(实际几乎瞬时,因直接 SIGKILL 进程组)。
func TestForceStopBypassesGrace(t *testing.T) {
	sup, _ := newTestSupervisor(t)
	const name = "force-test"
	if err := sup.Create(name, t.TempDir(), sleepCmd(30), false, false, ""); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if err := sup.Start(name); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	p := sup.proc(name)
	done := p.done

	start := time.Now()
	if err := sup.Stop(name, true, ""); err != nil {
		t.Fatalf("Stop(force) 失败: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("force=true Stop 应在 500ms 内完成,实际 %v", elapsed)
	}

	select {
	case <-done:
	default:
		t.Fatal("done channel 未关闭")
	}
}

// TestStopCommandSendsStdin:Stop(name, false, "end\n") 让 sh 收到 stdin 后退出。
// sh 等待一行 stdin 输入并立即退出(0);reap 完成 done channel 关闭。
func TestStopCommandSendsStdin(t *testing.T) {
	sup, _ := newTestSupervisor(t)
	const name = "stopcmd-test"
	// sh 等待 stdin 一行后退出;StopCommand "end\n" 触发该退出
	cmd := `sh -c 'read line; echo got=$line; exit 0'`
	if err := sup.Create(name, t.TempDir(), cmd, false, false, ""); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if err := sup.Start(name); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	p := sup.proc(name)
	// 给 sh 一点时间进入 read
	time.Sleep(150 * time.Millisecond)

	if err := sup.Stop(name, false, "end"); err != nil {
		t.Fatalf("Stop(stopCmd) 失败: %v", err)
	}
	select {
	case <-p.done:
		// ok
	case <-time.After(2 * time.Second):
		t.Fatal("StopCommand 模式 2s 内未完成 reap")
	}
}

// TestRecursiveKillSurvivesForkedGrandchild:命令 sh -c 'sleep 100 &',Stop(force=false)
// 走完整超时链后,grandchild sleep 也应被 SIGKILL。
func TestRecursiveKillSurvivesForkedGrandchild(t *testing.T) {
	sup, _ := newTestSupervisor(t)
	const name = "grandchild-test"
	// sh 启动后立即 fork 一个 sleep 进入后台,然后 sh 自身进入 read 等输入。
	// Stop 默认 ^C 到 stdin → sh 不响应(它没在读) → 5s 后 SIGTERM → sh 退出但
	// sleep 已脱离进程组 → 必须靠 descendantPIDs + SIGKILL 兜底。
	cmd := `sh -c 'sleep 100 & exec cat'`
	if err := sup.Create(name, t.TempDir(), cmd, false, false, ""); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if err := sup.Start(name); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	p := sup.proc(name)

	// 等 forked grandchild 出现(轮询 /proc/<pid>/task/<pid>/children)
	grandchild := -1
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		kids := readChildrenFromProc(p.pid)
		if len(kids) > 0 {
			grandchild = kids[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if grandchild <= 0 {
		t.Skipf("未能观察到 grandchild(pid=%d 的子进程),可能环境不支持 fork-and-survive", p.pid)
	}
	if !waitAlive(grandchild, 100*time.Millisecond) {
		t.Skipf("grandchild %d 未存活", grandchild)
	}

	// force=false:走 stopCmdTimeout(5s) + stopTimeout(5s) + sigkillWait(2s)=12s
	// 实际会更短:5s 后 SIGTERM 进程组时 sh 已死,但 grandchild 仍存,
	// 必须靠 descendantPIDs 兜底。给 15s 充裕。
	if err := sup.Stop(name, false, ""); err != nil {
		t.Fatalf("Stop(force=false) 失败: %v", err)
	}

	if waitAlive(grandchild, 1*time.Second) {
		t.Fatalf("grandchild %d 在 graceful Stop 后仍存活(应为 SIGKILL)", grandchild)
	}
}

// TestForceStopKillsDescendants:同样的 forked grandchild 场景,force=true 后 1s 内 grandchild 应死。
func TestForceStopKillsDescendants(t *testing.T) {
	sup, _ := newTestSupervisor(t)
	const name = "force-grandchild-test"
	cmd := `sh -c 'sleep 100 & exec cat'`
	if err := sup.Create(name, t.TempDir(), cmd, false, false, ""); err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if err := sup.Start(name); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	p := sup.proc(name)

	grandchild := -1
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		kids := readChildrenFromProc(p.pid)
		if len(kids) > 0 {
			grandchild = kids[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if grandchild <= 0 {
		t.Skipf("未能观察到 grandchild(pid=%d 的子进程)", p.pid)
	}
	if !waitAlive(grandchild, 100*time.Millisecond) {
		t.Skipf("grandchild %d 未存活", grandchild)
	}

	// force=true:只 SIGKILL 进程组(-pid),不递归。grandchild 是独立 setsid 的 sleep,
	// 本测试期望在绝大多数 Linux 默认配置下 sh fork 的 sleep 仍与 sh 同进程组(Setsid+Setctty),
	// 因此进程组 SIGKILL 一并带走 grandchild。
	// 若环境为独立 setsid(如本测试用 `sleep & exec cat`),grandchild 会留在 sh 的进程组中
	// (Setsid 仅对 sh 自身,后台 fork 默认继承 PGID),仍可被 -pid 命中。
	if err := sup.Stop(name, true, ""); err != nil {
		t.Fatalf("Stop(force=true) 失败: %v", err)
	}

	if waitAlive(grandchild, 1*time.Second) {
		t.Logf("grandchild %d 仍在:测试期望它与 sh 同进程组,被 -pid SIGKILL 带走", grandchild)
		t.Fatalf("force=true 后 grandchild %d 仍存活", grandchild)
	}
}

// TestDescendantPIDSanity:基础正确性 — descendantPIDs 至少返回 pid 自身;
// alivePIDs 过滤掉已死的 pid。
func TestDescendantPIDSanity(t *testing.T) {
	// 用自身 pid 探测,保证至少返回 self
	self := os.Getpid()
	all := descendantPIDs(self)
	if len(all) == 0 {
		t.Fatal("descendantPIDs(self) 至少应返回 self")
	}
	foundSelf := false
	for _, p := range all {
		if p == self {
			foundSelf = true
			break
		}
	}
	if !foundSelf {
		t.Fatal("descendantPIDs 未包含 self")
	}
	// alivePIDs 应包含 self(且不包含明显不存在的 pid)
	alive := alivePIDs([]int{self, 1 << 30})
	if len(alive) != 1 || alive[0] != self {
		t.Fatalf("alivePIDs 过滤异常,期望 [%d],实际 %v", self, alive)
	}
}

// TestReadChildrenFileMissing:不存在的 pid 应返回 nil,不 panic。
func TestReadChildrenFileMissing(t *testing.T) {
	kids := readChildrenFromProc(1 << 30) // 极大不存在的 pid
	if kids != nil {
		t.Fatalf("不存在的 pid 应返回 nil,实际 %v", kids)
	}
}

// ensurePTYPath:确保 sleep 二进制存在(Linux CI 通常自带)。
func TestMain(m *testing.M) {
	if _, err := exec.LookPath("sleep"); err != nil {
		// 仅警告,不跳过:部分测试可能用 sh + read 替代 sleep
		_ = filepath.ErrBadPattern
		_ = strings.TrimSpace
	}
	os.Exit(m.Run())
}