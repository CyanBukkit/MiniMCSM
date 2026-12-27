package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

const MaxPlanIntervalSeconds = 2147483

// StartupPlan 持久保存启动顺序；不影响实例自身的 autostart 配置。
type StartupPlan struct {
	Name     string   `json:"name"`
	Names    []string `json:"names"`
	Interval int      `json:"interval"` // 相邻启动请求之间的秒数
}

func (p StartupPlan) Validate() error {
	if err := ValidateName(p.Name); err != nil {
		return fmt.Errorf("编排名: %w", err)
	}
	if len(p.Names) == 0 {
		return fmt.Errorf("编排至少需要一个实例")
	}
	seen := make(map[string]bool)
	for _, name := range p.Names {
		if err := ValidateName(name); err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("实例名 %q 重复", name)
		}
		seen[name] = true
	}
	if p.Interval < 0 || p.Interval > MaxPlanIntervalSeconds {
		return fmt.Errorf("间隔须为 0～%d 的整数秒", MaxPlanIntervalSeconds)
	}
	return nil
}

func planPath(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	return filepath.Join(BaseDir(), "plans", name+".json"), nil
}

// SavePlan 同名覆盖用于重新排序，原子替换避免中途写坏已有编排。
func SavePlan(p StartupPlan) error {
	if err := p.Validate(); err != nil {
		return err
	}
	path, err := planPath(p.Name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".plan-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func LoadPlan(name string) (*StartupPlan, error) {
	path, err := planPath(name)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取编排 %q: %w", name, err)
	}
	var p StartupPlan
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("解析编排 %q: %w", name, err)
	}
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("编排 %q: %w", name, err)
	}
	if p.Name != name {
		return nil, fmt.Errorf("编排名与文件名不一致: %q", name)
	}
	return &p, nil
}

func ListPlans() ([]StartupPlan, error) {
	entries, err := os.ReadDir(filepath.Join(BaseDir(), "plans"))
	if os.IsNotExist(err) {
		return []StartupPlan{}, nil
	}
	if err != nil {
		return nil, err
	}
	plans := []StartupPlan{}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		name := entry.Name()[:len(entry.Name())-len(".json")]
		p, err := LoadPlan(name)
		if err != nil {
			return nil, err
		}
		plans = append(plans, *p)
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].Name < plans[j].Name })
	return plans, nil
}

func RemovePlan(name string) error {
	path, err := planPath(name)
	if err != nil {
		return err
	}
	return os.Remove(path)
}
