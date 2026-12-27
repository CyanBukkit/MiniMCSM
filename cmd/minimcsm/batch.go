package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"gitee.com/cyanbukkit/minimcsm/internal/config"
	"gitee.com/cyanbukkit/minimcsm/internal/protocol"
)

const defaultBatchIntervalSeconds = 90
const maxBatchIntervalSeconds = config.MaxPlanIntervalSeconds

func parseBatchInterval(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return defaultBatchIntervalSeconds * time.Second, nil
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds < 0 || seconds > maxBatchIntervalSeconds {
		return 0, fmt.Errorf("间隔须为 0～%d 的整数秒", maxBatchIntervalSeconds)
	}
	return time.Duration(seconds) * time.Second, nil
}

func parseBatchNames(value string) ([]string, error) {
	names := strings.Split(value, ",")
	seen := make(map[string]bool)
	for i, name := range names {
		name = strings.TrimSpace(name)
		if err := config.ValidateName(name); err != nil {
			return nil, err
		}
		if seen[name] {
			return nil, fmt.Errorf("实例名 %q 重复", name)
		}
		seen[name] = true
		names[i] = name
	}
	return names, nil
}

// runBatchRequests 不预查状态，不跳过已运行/停止的目标；每条请求返回后才等待间隔。
// do 每次使用独立连接；单项失败记录后继续，最后一项之后不等待。
func runBatchRequests(req protocol.Request, names []string, interval time.Duration,
	do func(protocol.Request) (*protocol.Response, error), wait func(time.Duration)) *protocol.Response {
	resp := &protocol.Response{OK: true}
	failures := 0
	for i, name := range names {
		req.Name = name
		item := protocol.BatchResult{Name: name}
		result, err := do(req)
		if err != nil {
			item.Error = err.Error()
		} else {
			item.OK = result.OK
			item.Error = result.Error
			item.Message = result.Message
		}
		if !item.OK {
			failures++
		}
		resp.Results = append(resp.Results, item)
		if i < len(names)-1 && interval > 0 {
			wait(interval)
		}
	}
	resp.Message = fmt.Sprintf("批量 %s 完成: 成功 %d，失败 %d", req.Kind, len(names)-failures, failures)
	if failures > 0 {
		resp.OK = false
		errors := []string{resp.Message}
		for _, item := range resp.Results {
			if !item.OK {
				errors = append(errors, item.Name+": "+item.Error)
			}
		}
		resp.Error = strings.Join(errors, "; ")
	}
	return resp
}
