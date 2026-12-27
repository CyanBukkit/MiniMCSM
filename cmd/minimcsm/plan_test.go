//go:build linux

package main

import (
	"reflect"
	"testing"

	"gitee.com/cyanbukkit/minimcsm/internal/config"
)

func TestPlanCommands(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	resp, err := executePlan([]string{"save", "--name", "network", "--names", "BC,login,lobby,survival,bedwars"})
	if err != nil || !resp.OK || resp.Plan.Interval != 90 {
		t.Fatalf("save: %+v, %v", resp, err)
	}
	want := resp.Plan
	resp, err = executePlan([]string{"show", "--name", "network"})
	if err != nil || !reflect.DeepEqual(resp.Plan, want) {
		t.Fatalf("show: %+v, %v", resp, err)
	}
	resp, err = executePlan([]string{"list"})
	if err != nil || !reflect.DeepEqual(*resp.Plans, []config.StartupPlan{*want}) {
		t.Fatalf("list: %+v, %v", resp, err)
	}
	if _, err := executePlan([]string{"remove", "--name", "network"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		nil, {"invalid"}, {"save"}, {"save", "--name", "network", "--names", "BC,BC"},
		{"save", "--name", "network", "--names", "BC", "--interval", "-1"},
		{"show", "--name", "network"}, {"list", "unexpected"}, {"list", "--names", "BC"},
	} {
		if _, err := executePlan(args); err == nil {
			t.Fatalf("accepted: %v", args)
		}
	}
}
