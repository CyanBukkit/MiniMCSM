package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPlanPersistenceAndReorder(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plans, err := ListPlans()
	if err != nil || len(plans) != 0 {
		t.Fatalf("initial list: %v, %v", plans, err)
	}
	p := StartupPlan{Name: "network", Names: []string{"BC", "bedwars", "lobby", "login", "survival"}, Interval: 90}
	if err := SavePlan(p); err != nil {
		t.Fatal(err)
	}
	p.Names = []string{"BC", "login", "lobby", "survival", "bedwars"}
	p.Interval = 0
	if err := SavePlan(p); err != nil {
		t.Fatal(err)
	}
	got, err := LoadPlan(p.Name)
	if err != nil || !reflect.DeepEqual(got, &p) {
		t.Fatalf("reload: %+v, %v", got, err)
	}
	plans, err = ListPlans()
	if err != nil || !reflect.DeepEqual(plans, []StartupPlan{p}) {
		t.Fatalf("list: %v, %v", plans, err)
	}
	if err := RemovePlan(p.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPlan(p.Name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed plan: %v", err)
	}
}

func TestInvalidPlanDoesNotReplaceSavedPlan(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	valid := StartupPlan{Name: "network", Names: []string{"BC", "login"}, Interval: 90}
	if err := SavePlan(valid); err != nil {
		t.Fatal(err)
	}
	for _, p := range []StartupPlan{
		{Name: "../outside", Names: []string{"BC"}},
		{Name: "network"},
		{Name: "network", Names: []string{"BC", "BC"}},
		{Name: "network", Names: []string{"../bad"}},
		{Name: "network", Names: []string{"BC"}, Interval: -1},
		{Name: "network", Names: []string{"BC"}, Interval: MaxPlanIntervalSeconds + 1},
	} {
		if err := SavePlan(p); err == nil {
			t.Fatalf("accepted invalid plan: %+v", p)
		}
	}
	got, err := LoadPlan(valid.Name)
	if err != nil || !reflect.DeepEqual(got, &valid) {
		t.Fatalf("invalid save overwrote valid plan: %+v, %v", got, err)
	}
	for _, name := range []string{"../network", "", "a/b"} {
		if err := RemovePlan(name); err == nil {
			t.Fatalf("remove accepted %q", name)
		}
	}
}

func TestPlanRejectsCorruptFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, _ := planPath("network")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		`{`,
		`{"name":"other","names":["BC"],"interval":90}`,
		`{"name":"network","names":["BC","BC"],"interval":90}`,
		`{"name":"network","names":["BC"],"interval":-1}`,
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPlan("network"); err == nil {
			t.Fatalf("accepted corrupt file: %s", data)
		}
	}
}
