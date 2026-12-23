package main

import (
	"os"
	"path/filepath"
	"strings"
)

type processMemory struct {
	PID        int     `json:"pid"`
	Parent     int     `json:"-"`
	Name       string  `json:"name"`
	Role       string  `json:"role"`
	WorkingSet *uint64 `json:"working_set_bytes"`
	Private    *uint64 `json:"private_bytes"`
}

func processRole(name string) string {
	return strings.TrimSuffix(strings.ToLower(filepath.Base(name)), ".exe")
}

func runtimeMemory(dbPID int) map[string]any {
	pid := os.Getpid()
	processes := []processMemory{}
	self := readProcess(pid)
	self.Role = "ac2"
	processes = append(processes, self)
	seen := map[int]bool{pid: true}
	// Follow the actual launcher ancestry, including a managed AC2
	// supervisor if one is present, rather than counting unrelated installs.
	for parent := self.Parent; parent > 0 && !seen[parent]; {
		seen[parent] = true
		p := readProcess(parent)
		role := processRole(p.Name)
		if role == "ac2" || role == "ac2-updater" {
			p.Role = role
			processes = append(processes, p)
		}
		parent = p.Parent
	}
	database := processMemory{Role: "mariadbd", PID: dbPID}
	if dbPID > 0 {
		p := readProcess(dbPID)
		if name := processRole(p.Name); name == "mariadbd" || name == "mysqld" {
			database = p
			database.Role = "mariadbd"
		}
	}
	processes = append(processes, database)
	sum := func(value func(processMemory) *uint64) *uint64 {
		var n uint64
		for _, p := range processes {
			v := value(p)
			if v == nil {
				return nil
			}
			n += *v
		}
		return &n
	}
	return map[string]any{"processes": processes, "combined_working_set_bytes": sum(func(p processMemory) *uint64 { return p.WorkingSet }), "combined_private_bytes": sum(func(p processMemory) *uint64 { return p.Private })}
}

func deliveryTiming(in *injection) map[string]any {
	groups := []struct {
		key    string
		source []string
	}{
		{"observation", []string{"observe", "session"}},
		{"retrieval", []string{"embed", "body", "select"}},
		{"preprocessing", []string{"preprocess"}},
		{"narrative", []string{"narrative"}},
		{"delivery", []string{"other"}},
	}
	stageMS := map[string]int64{}
	for _, s := range in.Stages {
		stageMS[s.Name] += s.MS
	}
	var measured int64
	stages := []map[string]any{}
	for _, g := range groups {
		var n int64
		known := len(in.Stages) > 0
		for _, s := range g.source {
			v, ok := stageMS[s]
			known = known && ok
			n += v
		}
		measured += n
		var ms *int64
		if known {
			ms = &n
		}
		stages = append(stages, map[string]any{"key": g.key, "source_stages": g.source, "elapsed_ms": ms})
	}
	var residual *int64
	if len(in.Stages) > 0 {
		n := in.TotalMS - measured
		residual = &n
	}
	return map[string]any{"stages": stages, "total_ms": in.TotalMS, "residual_ms": residual}
}
