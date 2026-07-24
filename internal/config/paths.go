/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: Unix socket 路径与守护进程日志路径解析(不修改 config.go 既有签名)
 */
package config

import (
	"os"
	"path/filepath"
)

// SocketPath 返回 CLI 与守护进程通信用的 Unix socket 路径。
// 优先使用 $XDG_RUNTIME_DIR/minimcsm.sock(登录会话专属、tmpfs、权限受控),
// 否则回退到 ~/.config/minimcsm/minimcsm.sock。
func SocketPath() string {
	if runtime := os.Getenv("XDG_RUNTIME_DIR"); runtime != "" {
		return filepath.Join(runtime, "minimcsm.sock")
	}
	return filepath.Join(BaseDir(), "minimcsm.sock")
}

// DaemonLogPath 返回守护进程自身(被 client 自动拉起时)的标准输出/错误日志文件路径。
func DaemonLogPath() string {
	return filepath.Join(LogDir(), "daemon.log")
}
