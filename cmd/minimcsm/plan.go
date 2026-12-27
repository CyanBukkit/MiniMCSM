//go:build linux

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"gitee.com/cyanbukkit/minimcsm/internal/config"
)

type planResponse struct {
	OK      bool                  `json:"ok"`
	Error   string                `json:"error,omitempty"`
	Message string                `json:"message,omitempty"`
	Plan    *config.StartupPlan   `json:"plan,omitempty"`
	Plans   *[]config.StartupPlan `json:"plans,omitempty"`
}

func runPlan(args []string) {
	asJSON := false
	// 即使参数或子命令错误，也遵守 --json 输出约定。
	for _, arg := range args {
		if arg == "--json" || arg == "--json=true" {
			asJSON = true
		}
	}
	resp, err := executePlan(args)
	if err != nil {
		resp = planResponse{Error: err.Error()}
	}
	if asJSON {
		data, _ := json.Marshal(resp)
		fmt.Println(string(data))
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
	} else {
		if resp.Message != "" {
			fmt.Println(resp.Message)
		}
		if resp.Plan != nil {
			printPlan(*resp.Plan)
		}
		if resp.Plans != nil {
			for _, p := range *resp.Plans {
				printPlan(p)
			}
		}
	}
	if err != nil {
		os.Exit(1)
	}
}

func printPlan(p config.StartupPlan) {
	fmt.Printf("%s: %s (间隔 %d 秒)\n", p.Name, strings.Join(p.Names, " -> "), p.Interval)
}

func executePlan(args []string) (planResponse, error) {
	if len(args) == 0 {
		return planResponse{}, fmt.Errorf("用法: minimcsm plan save|show|list|remove [参数]")
	}
	action := args[0]
	fs := flag.NewFlagSet("plan "+action, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Bool("json", false, "输出 JSON")
	var name, names, interval string
	switch action {
	case "save":
		fs.StringVar(&names, "names", "", "按启动顺序排列的实例名，逗号分隔")
		fs.StringVar(&interval, "interval", "", "启动间隔秒数，默认90")
		fallthrough
	case "show", "remove":
		fs.StringVar(&name, "name", "", "编排名")
	case "list":
	default:
		return planResponse{}, fmt.Errorf("未知编排操作: %s", action)
	}
	if err := fs.Parse(args[1:]); err != nil {
		return planResponse{}, err
	}
	if fs.NArg() > 0 {
		return planResponse{}, fmt.Errorf("不支持的位置参数: %s", strings.Join(fs.Args(), " "))
	}
	resp := planResponse{OK: true}
	switch action {
	case "save":
		queue, err := parseBatchNames(names)
		if err != nil {
			return resp, err
		}
		delay, err := parseBatchInterval(interval)
		if err != nil {
			return resp, err
		}
		p := config.StartupPlan{Name: name, Names: queue, Interval: int(delay / time.Second)}
		if err := config.SavePlan(p); err != nil {
			return resp, err
		}
		resp.Plan = &p
		resp.Message = "启动编排已保存"
	case "show":
		p, err := config.LoadPlan(name)
		if err != nil {
			return resp, err
		}
		resp.Plan = p
	case "list":
		plans, err := config.ListPlans()
		if err != nil {
			return resp, err
		}
		resp.Plans = &plans
	case "remove":
		if err := config.RemovePlan(name); err != nil {
			return resp, err
		}
		resp.Message = "启动编排已删除（实例不受影响）"
	}
	return resp, nil
}
