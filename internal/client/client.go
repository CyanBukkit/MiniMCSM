//go:build linux

/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: CLI 用的 Unix socket 客户端——连接守护进程(必要时自动拉起)、收发协议消息
 */

package client

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"syscall"
	"time"

	"gitee.com/cyanbukkit/minimcsm/internal/config"
	"gitee.com/cyanbukkit/minimcsm/internal/protocol"
)

// Client 是与守护进程的一次性连接封装
type Client struct {
	conn   net.Conn
	reader *bufio.Reader
}

// Dial 连接 socket;若 daemon 未运行则自动 detached 拉起后重试
func Dial() (*Client, error) {
	socket := config.SocketPath()

	// 首次尝试直接连接
	if conn, err := net.Dial("unix", socket); err == nil {
		return &Client{conn: conn, reader: bufio.NewReader(conn)}, nil
	}

	// 连不上 → 尝试拉起 daemon
	if err := spawnDaemon(); err != nil {
		return nil, fmt.Errorf("守护进程未运行且自动启动失败: %w", err)
	}

	// 退避重试(最多约 3 秒)
	var lastErr error
	for i := 0; i < 30; i++ {
		time.Sleep(100 * time.Millisecond)
		conn, err := net.Dial("unix", socket)
		if err == nil {
			return &Client{conn: conn, reader: bufio.NewReader(conn)}, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("连接守护进程失败: %w", lastErr)
}

// spawnDaemon 以 detached(独立会话)方式拉起 `minimcsm daemon`
func spawnDaemon() error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("无法定位自身可执行文件: %w", err)
	}
	// 确保日志目录存在,重定向 daemon 的 stdout/stderr 到日志文件
	if _, err := config.NewStore(); err != nil {
		return err
	}
	logFile, err := os.OpenFile(config.DaemonLogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer logFile.Close()

	cmd := exec.Command(self, "daemon")
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	// Setsid 让 daemon 脱离当前 SSH 会话独立运行
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	// 不 Wait,任其在后台运行;释放子进程句柄
	_ = cmd.Process.Release()
	return nil
}

// Close 关闭连接
func (c *Client) Close() error {
	return c.conn.Close()
}

// Do 发送一条请求并读取一条应答
func (c *Client) Do(req protocol.Request) (*protocol.Response, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if _, err := c.conn.Write(data); err != nil {
		return nil, err
	}
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var resp protocol.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// FollowLogs 发送 logs --follow 请求,循环读取 LogLine 并回调,直到连接关闭(EOF)
func (c *Client) FollowLogs(name string, tail int, onLine func(string)) error {
	req := protocol.Request{Kind: protocol.KindLogs, Name: name, Tail: tail, Follow: true}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err := c.conn.Write(data); err != nil {
		return err
	}

	// 第一行:Response{OK:...};此后每行都是 LogLine
	first, err := c.reader.ReadBytes('\n')
	if err != nil {
		return err
	}
	var resp protocol.Response
	if err := json.Unmarshal(first, &resp); err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("%s", resp.Error)
	}

	for {
		line, err := c.reader.ReadBytes('\n')
		if err != nil {
			return nil // EOF:连接关闭,正常结束
		}
		var ll protocol.LogLine
		if err := json.Unmarshal(line, &ll); err != nil {
			continue
		}
		onLine(ll.Line)
	}
}
