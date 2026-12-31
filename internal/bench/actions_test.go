package bench

import (
	"fmt"
	"slices"
	"testing"
)

func TestScheduleExpandsAndSorts(t *testing.T) {
	plan, err := schedule([]Action{
		{AtSeconds: 5, EverySeconds: 10, UntilSeconds: 25, Kill: "shop", StartAfterSeconds: 7},
		{AtSeconds: 12, ForSeconds: 20, Toxic: &Toxic{Proxy: "postgres", Type: "latency"}},
		{AtSeconds: 15, Restart: "redis"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range plan {
		got = append(got, fmt.Sprint(m.at, m.do))
	}
	want := []string{"5kill", "12start", "12spoil", "15kill", "15restart", "22start", "25kill", "32start", "32heal"}
	if !slices.Equal(got, want) {
		t.Errorf("schedule = %v\nwant %v", got, want)
	}
}

func TestScheduleRejects(t *testing.T) {
	toxic := &Toxic{Proxy: "redis", Type: "latency"}
	for name, a := range map[string]Action{
		"nothing to do":  {AtSeconds: 1},
		"two things":     {Restart: "redis", Kill: "shop", StartAfterSeconds: 1},
		"never started":  {Kill: "shop"},
		"never healed":   {Toxic: toxic},
		"never stops":    {Restart: "redis", EverySeconds: 5},
		"before opening": {AtSeconds: -1, Restart: "redis"},
	} {
		if _, err := schedule([]Action{a}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestBusiest(t *testing.T) {
	var all []usage
	for i := range 20 {
		cores := 0.1
		if i >= 5 && i < 11 { // busy for exactly one window
			cores = 0.45
		}
		all = append(all, usage{service: "haproxy", name: "dropday-haproxy-1", cores: cores},
			usage{service: "postgres", name: "dropday-postgres-1", cores: 9})
	}
	all[2].cores = 5 // one spike is not an overload
	got := busiest(all, map[string]float64{"haproxy": 0.5})
	if len(got) != 1 || got["haproxy"] < 0.899 {
		t.Errorf("busiest = %v", got)
	}
}

func TestParseUsage(t *testing.T) {
	got := parseUsage([]byte(`{"Name":"dropday-shop-2","CPUPerc":"37.50%","MemUsage":"12MiB / 256MiB"}
{"Name":"someone-else-1","CPUPerc":"99%"}
{"Name":"dropday-swarm-run-0ab","CPUPerc":"250.00%","MemUsage":"1GiB / 4GiB"}`), 3)
	if len(got) != 2 || got[0].service != "shop" || got[0].cores != 0.375 || got[1].service != "swarm" || got[1].cores != 2.5 {
		t.Errorf("usage = %+v", got)
	}
}

func TestCPULimitsAreKnown(t *testing.T) {
	limits, err := cpuLimits("../../" + benchCompose)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"haproxy", "toxiproxy", "swarm"} {
		if limits[tool] == 0 {
			t.Errorf("%s has no CPU limit", tool)
		}
	}
}
