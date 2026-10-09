//go:build linux

/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: 伪终端(PTY)分配——给子进程一个真终端,使其 isatty() 为真从而输出 ANSI 颜色。
 *       daemon 持有 master(ptmx),子进程持有 slave(pts);二者天然形成"挂断即终止"关系。
 */

package daemon

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// openPTY 打开一对伪终端,返回 master(ptmx)与 slave(pts)。
// 调用方:把 pts 作为子进程的 stdin/stdout/stderr,启动后在父进程侧 Close(pts),
// 之后对 ptmx 读=收子进程输出、写=向子进程 stdin 送数据。
func openPTY() (ptmx *os.File, pts *os.File, err error) {
	// O_NOCTTY:父进程打开 master 时不要把它当作自己的控制终端。
	ptmx, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("打开 /dev/ptmx 失败: %w", err)
	}
	// 解锁 slave(TIOCSPTLCK 传入 int* 指向 0)
	if e := unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0); e != nil {
		_ = ptmx.Close()
		return nil, nil, fmt.Errorf("解锁 pts 失败: %w", e)
	}
	// 取 slave 编号(TIOCGPTN 返回 int)
	n, e := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
	if e != nil {
		_ = ptmx.Close()
		return nil, nil, fmt.Errorf("获取 pts 编号失败: %w", e)
	}
	ptsName := fmt.Sprintf("/dev/pts/%d", n)
	pts, err = os.OpenFile(ptsName, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		_ = ptmx.Close()
		return nil, nil, fmt.Errorf("打开 %s 失败: %w", ptsName, err)
	}
	return ptmx, pts, nil
}

// setWinsize 设置终端窗口尺寸。对只读日志控制台,固定尺寸即可(程序据此决定换行/进度条宽度)。
func setWinsize(f *os.File, rows, cols uint16) {
	_ = unix.IoctlSetWinsize(int(f.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})
}
