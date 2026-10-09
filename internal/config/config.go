/*
 * 项目名称：CyanSSH 连接平台 — MiniMCSM 后台进程管理器
 * 著作权人：大庆方韵网络信息科技有限公司  葛宝艳  张峰帆
 * 版本号：V1.0
 * 版权所有 (c) 2025 大庆方韵网络信息科技有限公司
 *
 * 本程序受著作权法和国际公约保护，未经许可不得复制或分发
 * 功能: 实例配置的持久化(instances.json)与路径解析，全部落在用户目录下(不越权)
 */
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// Instance 是一个被管理进程的持久化配置
type Instance struct {
	Name        string `json:"name"`
	Dir         string `json:"dir"`                   // 工作目录(绝对路径)
	Command     string `json:"command"`               // 启动命令行(通过 sh -c 执行)
	Autostart   bool   `json:"autostart"`             // 守护进程启动时是否自动拉起
	AutoRestart bool   `json:"autoRestart"`           // 进程退出后是否自动重启(用户主动 停止/重启/删除 除外)
	StopCommand string `json:"stopCommand,omitempty"` // 自定义停止指令(空=默认 ^C)
	CreatedAt   string `json:"createdAt"`
}

// validName 实例名白名单:只允许字母数字下划线连字符，防止路径穿越/命令注入
var validName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidateName 校验实例名合法性
func ValidateName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("非法实例名 %q(只允许字母数字、下划线、连字符，长度 1-64)", name)
	}
	return nil
}

// Store 管理 instances.json 的读写(内存缓存 + 并发安全)
type Store struct {
	mu        sync.RWMutex
	path      string
	instances map[string]*Instance
}

// BaseDir 返回 minimcsm 的用户配置根目录:~/.config/minimcsm
func BaseDir() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "minimcsm")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".config", "minimcsm")
}

// LogDir 返回日志目录:~/.config/minimcsm/logs
func LogDir() string {
	return filepath.Join(BaseDir(), "logs")
}

// NewStore 打开(或初始化)配置存储
func NewStore() (*Store, error) {
	base := BaseDir()
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(LogDir(), 0700); err != nil {
		return nil, err
	}
	s := &Store{
		path:      filepath.Join(base, "instances.json"),
		instances: make(map[string]*Instance),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // 首次运行，空配置
		}
		return err
	}
	var list []*Instance
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	for _, inst := range list {
		s.instances[inst.Name] = inst
	}
	return nil
}

// Reload 重新从磁盘读取 instances.json，覆盖内存缓存。
// 用于:用户直接手改了配置文件后，管理端刷新能立即反映最新内容(否则只能等 daemon 重启)。
// 只刷新持久化配置；实例的运行态由 supervisor 的 procs map 保存，不受影响。
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// 先清空旧缓存，保证被删除的实例也能同步消失(而不是残留)
	s.instances = make(map[string]*Instance)
	return s.load()
}

// save 必须在持有写锁时调用
func (s *Store) save() error {
	list := make([]*Instance, 0, len(s.instances))
	for _, inst := range s.instances {
		list = append(list, inst)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	// 原子写:先写临时文件再 rename
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Add 新增实例(名称重复则报错)
func (s *Store) Add(inst *Instance) error {
	if err := ValidateName(inst.Name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.instances[inst.Name]; ok {
		return fmt.Errorf("实例 %q 已存在", inst.Name)
	}
	if inst.CreatedAt == "" {
		inst.CreatedAt = time.Now().Format(time.RFC3339)
	}
	s.instances[inst.Name] = inst
	return s.save()
}

// Update 更新实例配置(可选重命名)。
// name 定位现有实例;newName 非空且不等于 name 时执行重命名(校验合法性与重名);
// dir/command/autostart/autoRestart/stopCommand 为编辑后的完整新值,直接整体替换。CreatedAt 保持不变。
// 注意:本层只负责数据更新,重命名是否要求实例已停止由上层(supervisor)判断。
func (s *Store) Update(name, newName, dir, command string, autostart, autoRestart bool, stopCommand string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	inst, ok := s.instances[name]
	if !ok {
		return fmt.Errorf("实例 %q 不存在", name)
	}

	// 处理重命名
	if newName != "" && newName != name {
		if err := ValidateName(newName); err != nil {
			return err
		}
		if _, exists := s.instances[newName]; exists {
			return fmt.Errorf("实例 %q 已存在", newName)
		}
		// 迁移 map key:删旧建新,保留原 CreatedAt
		delete(s.instances, name)
		inst.Name = newName
		s.instances[newName] = inst
	}

	// 整体替换编辑字段
	inst.Dir = dir
	inst.Command = command
	inst.Autostart = autostart
	inst.AutoRestart = autoRestart
	inst.StopCommand = stopCommand

	return s.save()
}

// Remove 删除实例
func (s *Store) Remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.instances[name]; !ok {
		return fmt.Errorf("实例 %q 不存在", name)
	}
	delete(s.instances, name)
	return s.save()
}

// Get 返回实例配置副本
func (s *Store) Get(name string) (*Instance, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	inst, ok := s.instances[name]
	if !ok {
		return nil, false
	}
	cp := *inst
	return &cp, true
}

// All 返回所有实例配置副本
func (s *Store) All() []*Instance {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := make([]*Instance, 0, len(s.instances))
	for _, inst := range s.instances {
		cp := *inst
		list = append(list, &cp)
	}
	return list
}
