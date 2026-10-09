//go:build linux

/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: systemd --user 服务的安装/卸载,纯用户态,失败仅提示绝不提权
 */

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// serviceUnitPath 返回 systemd --user unit 文件路径
func serviceUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", "minimcsm.service"), nil
}

// runInstall 写入 systemd --user unit 并尝试启用(全部纯用户态)
func runInstall() {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误: 无法定位自身可执行文件:", err)
		os.Exit(1)
	}
	unitPath, err := serviceUnitPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0700); err != nil {
		fmt.Fprintln(os.Stderr, "错误: 创建 systemd 用户目录失败:", err)
		os.Exit(1)
	}

	unit := fmt.Sprintf(`[Unit]
Description=MiniMCSM 用户态后台进程管理器
After=default.target

[Service]
Type=simple
ExecStart=%s daemon
Restart=always
RestartSec=3

[Install]
WantedBy=default.target
`, self)

	if err := os.WriteFile(unitPath, []byte(unit), 0600); err != nil {
		fmt.Fprintln(os.Stderr, "错误: 写入 unit 文件失败:", err)
		os.Exit(1)
	}
	fmt.Println("已写入 systemd --user 服务:", unitPath)

	// 尝试 reload + enable --now;失败仅提示,不提权、不 sudo
	if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
		fmt.Printf("提示: systemctl --user daemon-reload 失败(%v),请手动执行:\n  systemctl --user daemon-reload\n%s\n", err, out)
	}
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", "minimcsm").CombinedOutput(); err != nil {
		fmt.Printf("提示: 启用服务失败(%v),请手动执行:\n  systemctl --user enable --now minimcsm\n%s\n", err, out)
	} else {
		fmt.Println("服务已启用并启动(systemctl --user enable --now minimcsm)")
	}

	// 尝试开启 linger 让服务在用户未登录时也能运行;失败仅提示,绝不 sudo
	user := os.Getenv("USER")
	if user == "" {
		user = os.Getenv("LOGNAME")
	}
	if out, err := exec.Command("loginctl", "enable-linger", user).CombinedOutput(); err != nil {
		fmt.Printf("提示: 开启 linger 失败(%v)。如需登出后仍保持运行,请手动执行:\n  loginctl enable-linger %s\n%s\n", err, user, out)
	} else {
		fmt.Println("已开启 linger(登出后服务仍保持运行)")
	}
	fmt.Println("安装完成。")
}

// runUninstall 停用并删除 systemd --user unit(不动 linger)
func runUninstall() {
	unitPath, err := serviceUnitPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
	if out, err := exec.Command("systemctl", "--user", "disable", "--now", "minimcsm").CombinedOutput(); err != nil {
		fmt.Printf("提示: 停用服务失败(%v),可手动执行:\n  systemctl --user disable --now minimcsm\n%s\n", err, out)
	} else {
		fmt.Println("服务已停用(systemctl --user disable --now minimcsm)")
	}
	if err := os.Remove(unitPath); err != nil {
		if os.IsNotExist(err) {
			fmt.Println("unit 文件不存在,无需删除:", unitPath)
		} else {
			fmt.Fprintln(os.Stderr, "错误: 删除 unit 文件失败:", err)
			os.Exit(1)
		}
	} else {
		fmt.Println("已删除 unit 文件:", unitPath)
	}
	_, _ = exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput()
	fmt.Println("卸载完成(linger 未改动)。")
}
