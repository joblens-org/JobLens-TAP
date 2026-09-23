package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInventoryLookupPrefersUniqueFullNameAndRejectsAmbiguity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.json")
	data := `{
		"nodes": [
			{"hostname":"worker.example.test", "cpu_model":"first"},
			{"hostname":"worker.other.test", "cpu_model":"second"},
			{"hostname":"worker.example.test", "cpu_model":"duplicate"}
		]
	}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	inventory, err := LoadInventory(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, status := inventory.Lookup("worker"); status != "ambiguous" {
		t.Fatalf("short name status = %q, want ambiguous", status)
	}
	if _, status := inventory.Lookup("worker.example.test"); status != "ambiguous" {
		t.Fatalf("duplicate exact name status = %q, want ambiguous", status)
	}

	unique := &Inventory{Nodes: []InventoryNode{
		{Hostname: "worker.example.test", Hardware: Hardware{CPUModel: "first"}},
		{Hostname: "worker.other.test", Hardware: Hardware{CPUModel: "second"}},
	}}
	hardware, status := unique.Lookup("WORKER.EXAMPLE.TEST. ")
	if status != "matched" || hardware.CPUModel != "first" || hardware.Source != "inventory" {
		t.Fatalf("full-name lookup = %#v, %q", hardware, status)
	}
}

func TestInventoryLookupUsesGloballyUniqueShortName(t *testing.T) {
	inventory := &Inventory{Nodes: []InventoryNode{
		{Hostname: "unique.cluster.test", Hardware: Hardware{CPUModel: "model"}},
	}}

	hardware, status := inventory.Lookup("unique")
	if status != "matched" || hardware.CPUModel != "model" {
		t.Fatalf("short-name lookup = %#v, %q", hardware, status)
	}
	if _, status := inventory.Lookup("missing.cluster.test"); status != "missing" {
		t.Fatalf("FQDN fallback status = %q, want missing", status)
	}
}

func TestLoadInventoryDropsExtraAssetsAndRejectsNegativeNumbers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.json")
	data := `{
		"updated_at":"2026-09-23T00:00:00Z",
		"nodes":[{
			"hostname":"safe.example.test",
			"cpu_model":"AMD EPYC",
			"physical_cores":64,
			"password":"do-not-expose",
			"storage":{"serial":"secret-disk"},
			"network":{"mac":"00:00:00:00:00:00"}
		}]
	}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	inventory, err := LoadInventory(path)
	if err != nil {
		t.Fatal(err)
	}
	hardware, status := inventory.Lookup("safe.example.test")
	if status != "matched" || hardware.PhysicalCores == nil || *hardware.PhysicalCores != 64 {
		t.Fatalf("lookup = %#v, %q", hardware, status)
	}
	encoded, err := json.Marshal(hardware)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) == "" || containsAny(string(encoded), "do-not-expose", "secret-disk", "00:00:00:00:00:00") {
		t.Fatalf("hardware exposed unrelated inventory values: %s", encoded)
	}

	if err := os.WriteFile(path, []byte(`{"nodes":[{"hostname":"bad","threads":-1}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadInventory(path); err == nil {
		t.Fatal("LoadInventory accepted a negative hardware value")
	}
}

func TestHardwareFromAgentConvertsUnitsAndLeavesUnknownsNil(t *testing.T) {
	hardware := HardwareFromAgent(map[string]any{
		"cpu": map[string]any{
			"model":        "Intel Xeon",
			"architecture": "x86_64",
			"cores":        float64(32),
			"threads":      float64(64),
		},
		"memory": map[string]any{"total_gb": float64(128)},
		"gpu": []any{
			map[string]any{"model": "NVIDIA A100", "memory_gb": float64(80)},
			map[string]any{"model": "NVIDIA A100", "memory_gb": float64(80)},
		},
		"system":       map[string]any{"serial_number": "private"},
		"collected_at": "2026-09-23 12:34:56",
	})

	if hardware.Source != "agent" || hardware.UpdatedAt != "2026-09-23 12:34:56" || hardware.CPUModel != "Intel Xeon" || hardware.CPUArch != "x86_64" {
		t.Fatalf("unexpected agent hardware: %#v", hardware)
	}
	if hardware.PhysicalCores == nil || *hardware.PhysicalCores != 32 || hardware.Threads == nil || *hardware.Threads != 64 {
		t.Fatalf("CPU counts = %#v", hardware)
	}
	if hardware.SystemMemoryBytes == nil || *hardware.SystemMemoryBytes != 128*(1<<30) || hardware.MemoryBytes != nil {
		t.Fatalf("memory = %#v", hardware)
	}
	if len(hardware.GPUs) != 1 || hardware.GPUs[0].Count != 2 || hardware.GPUs[0].MemoryBytes == nil || *hardware.GPUs[0].MemoryBytes != 80*(1<<30) {
		t.Fatalf("GPUs = %#v", hardware.GPUs)
	}

	unknown := HardwareFromAgent(map[string]any{
		"cpu":    map[string]any{"model": "Unknown", "cores": float64(0), "threads": float64(0)},
		"memory": map[string]any{"total_gb": float64(0)},
		"gpu":    []any{map[string]any{"model": "Unknown", "memory_gb": float64(0)}},
	})
	if unknown.CPUModel != "" || unknown.PhysicalCores != nil || unknown.Threads != nil || unknown.SystemMemoryBytes != nil || unknown.GPUs[0].MemoryBytes != nil {
		t.Fatalf("unknown values must not become zero fallbacks: %#v", unknown)
	}
}

func TestLoadInventoryEmptyPathReturnsEmptyInventory(t *testing.T) {
	inventory, err := LoadInventory("")
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Nodes) != 0 {
		t.Fatalf("nodes = %#v, want empty", inventory.Nodes)
	}
}

func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if len(needle) > 0 && strings.Contains(value, needle) {
			return true
		}
	}
	return false
}
