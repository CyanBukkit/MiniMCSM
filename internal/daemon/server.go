//go:build linux

/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: Unix socket 服务端——监听连接、分发请求到 Supervisor、优雅退出
 */

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"gitee.com/cyanbukkit/minimcsm/internal/config"
	"gitee.com/cyanbukkit/minimcsm/internal/protocol"
)

// Run 启动守护进程:监听 Unix socket 直到收到退出信号
func Run(socketPath string) error {
	store, err := config.NewStore()
	if err != nil {
		return fmt.Errorf("初始化配置存储失败: %w", err)
	}
	sup := NewSupervisor(store)

	// 先删除可能残留的旧 socket 文件(上次非正常退出),再监听
	_ = os.Remove(socketPath)
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("监听 socket %q 失败: %w", socketPath, err)
	}
	// socket 权限 0600:仅当前用户可读写,杜绝同机其他用户接入
	if err := os.Chmod(socketPath, 0600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return fmt.Errorf("设置 socket 权限失败: %w", err)
	}

	// 拉起自动启动实例
	sup.StartAutostart()

	// 监听退出信号,优雅关闭
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = ln.Close() // 使 Accept 返回错误,退出主循环
	}()

	fmt.Fprintf(os.Stderr, "[minimcsm] 守护进程已启动,监听 %s\n", socketPath)

	var wg sync.WaitGroup
	for {
		conn, err := ln.Accept()
		if err != nil {
			// listener 已关闭 → 退出
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			handleConn(conn, sup)
		}()
	}

	// 优雅退出:停止所有实例、等待连接处理完毕、清理 socket
	sup.StopAll()
	wg.Wait()
	_ = os.Remove(socketPath)
	fmt.Fprintf(os.Stderr, "[minimcsm] 守护进程已退出\n")
	return nil
}

// handleConn 处理单个客户端连接:读一行请求 → 分发 → 写回应答
func handleConn(conn net.Conn, sup *Supervisor) {
	defer conn.Close()
	reader := bufio.NewReader(conn)

	line, err := reader.ReadBytes('\n')
	if err != nil {
		return
	}
	var req protocol.Request
	if err := json.Unmarshal(line, &req); err != nil {
		writeResp(conn, protocol.Response{OK: false, Error: "请求解析失败: " + err.Error()})
		return
	}

	// logs --follow 走独立的流式处理
	if req.Kind == protocol.KindLogs && req.Follow {
		handleFollow(conn, sup, req)
		return
	}

	writeResp(conn, dispatch(sup, req))
}

// dispatch 处理非流式请求
func dispatch(sup *Supervisor, req protocol.Request) protocol.Response {
	switch req.Kind {
	case protocol.KindPing:
		// 上报本 daemon 的运行版本,供 CyanSSH 部署器判断是否过期需重启。
		return protocol.Response{OK: true, Version: protocol.Version, Message: fmt.Sprintf("pong (protocol v%d, minimcsm %s)", protocol.ProtocolVersion, protocol.Version)}

	case protocol.KindList:
		return protocol.Response{OK: true, List: sup.List()}

	case protocol.KindCreate:
		if err := sup.Create(req.Name, req.Dir, req.Command, req.Autostart, req.AutoRestart, req.StopCommand); err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		return protocol.Response{OK: true, Message: fmt.Sprintf("实例 %q 已创建", req.Name)}

	case protocol.KindUpdate:
		if err := sup.Update(req.Name, req.NewName, req.Dir, req.Command, req.Autostart, req.AutoRestart, req.StopCommand); err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		// 查询更新后最终名的状态(重命名时用 newName,否则用 name)
		finalName := req.Name
		if req.NewName != "" {
			finalName = req.NewName
		}
		st, _ := sup.Status(finalName)
		return protocol.Response{OK: true, Message: "已更新", Instance: &st}

	case protocol.KindRemove:
		if err := sup.Remove(req.Name); err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		return protocol.Response{OK: true, Message: fmt.Sprintf("实例 %q 已删除", req.Name)}

	case protocol.KindStart:
		if err := sup.Start(req.Name); err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		st, _ := sup.Status(req.Name)
		return protocol.Response{OK: true, Message: fmt.Sprintf("实例 %q 已启动", req.Name), Instance: &st}

	case protocol.KindStop:
		// 解析有效 stopCommand:request.StopCommand 优先(CLI 一次性覆盖),否则用 store 中的实例配置,否则空(=默认 ^C)
		effectiveCmd := req.StopCommand
		if effectiveCmd == "" {
			if inst, ok := sup.store.Get(req.Name); ok {
				effectiveCmd = inst.StopCommand
			}
		}
		if err := sup.Stop(req.Name, req.Force, effectiveCmd); err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		return protocol.Response{OK: true, Message: fmt.Sprintf("实例 %q 已停止", req.Name)}

	case protocol.KindRestart:
		// 与 stop 一致：请求中的一次性停止指令优先，否则使用实例配置。
		effectiveCmd := req.StopCommand
		if effectiveCmd == "" {
			if inst, ok := sup.store.Get(req.Name); ok {
				effectiveCmd = inst.StopCommand
			}
		}
		if err := sup.Restart(req.Name, req.Force, effectiveCmd); err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		st, _ := sup.Status(req.Name)
		return protocol.Response{OK: true, Message: fmt.Sprintf("实例 %q 已重启", req.Name), Instance: &st}

	case protocol.KindStatus:
		st, err := sup.Status(req.Name)
		if err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		return protocol.Response{OK: true, Instance: &st}

	case protocol.KindLogs:
		lines, err := sup.LogsTail(req.Name, req.Tail)
		if err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		return protocol.Response{OK: true, Lines: lines}

	case protocol.KindSend:
		if err := sup.SendCommand(req.Name, req.Command); err != nil {
			return protocol.Response{OK: false, Error: err.Error()}
		}
		return protocol.Response{OK: true, Message: "命令已发送"}

	default:
		return protocol.Response{OK: false, Error: fmt.Sprintf("未知请求类型 %q", req.Kind)}
	}
}

// handleFollow 处理 logs --follow:先回 Response{OK:true},随后持续推送 LogLine
func handleFollow(conn net.Conn, sup *Supervisor, req protocol.Request) {
	ch, err := sup.Subscribe(req.Name)
	if err != nil {
		writeResp(conn, protocol.Response{OK: false, Error: err.Error()})
		return
	}
	defer sup.Unsubscribe(req.Name, ch)

	// 关键:必须【先】发 Response{OK:true},再补历史 tail,最后进入实时推送。
	// 因为 client.FollowLogs 的契约是"第一行必是 Response,其后每行都是 LogLine"。
	// 若先发 tail(LogLine 帧),client 会把首条 LogLine 误当 Response 解析,
	// 得到 OK=false / Error="" → 返回空错误并退出 → WS 立即断开且无报错信息。
	if err := writeResp(conn, protocol.Response{OK: true}); err != nil {
		return
	}
	// 补发历史 tail(若指定)
	if req.Tail > 0 {
		if lines, e := sup.LogsTail(req.Name, req.Tail); e == nil {
			for _, l := range lines {
				if !writeLine(conn, l) {
					return
				}
			}
		}
	}

	// 检测客户端断开:后台读一个字节,EOF 时关连接触发退出
	done := make(chan struct{})
	go func() {
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		close(done)
	}()

	for {
		select {
		case line, ok := <-ch:
			if !ok {
				return
			}
			if !writeLine(conn, line) {
				return
			}
		case <-done:
			return
		}
	}
}

// writeResp 写回一行 JSON 应答
func writeResp(conn net.Conn, resp protocol.Response) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = conn.Write(data)
	return err
}

// writeLine 写回一行 LogLine(follow 模式);返回 false 表示写失败(客户端已断开)
func writeLine(conn net.Conn, line string) bool {
	data, err := json.Marshal(protocol.LogLine{Line: line})
	if err != nil {
		return false
	}
	data = append(data, '\n')
	_, err = conn.Write(data)
	return err == nil
}
