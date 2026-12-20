package admin

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

const maxInventoryBytes = 10 << 20

// Hardware 是管理端展示的、经过白名单筛选的节点硬件信息。
type Hardware struct {
	CPUModel          string `json:"cpu_model"`
	CPUArch           string `json:"cpu_arch"`
	PhysicalCores     *int64 `json:"physical_cores"`
	Threads           *int64 `json:"threads"`
	MemoryBytes       *int64 `json:"memory_bytes"`
	SystemMemoryBytes *int64 `json:"system_memory_bytes"`
	GPUs              []GPU  `json:"gpus"`
	Source            string `json:"source"`
	UpdatedAt         string `json:"updated_at"`
}

// GPU 是按型号聚合后的 GPU 静态信息。
type GPU struct {
	Model       string `json:"model"`
	Count       int64  `json:"count"`
	MemoryBytes *int64 `json:"memory_bytes"`
}

// InventoryNode 是清单中的单个节点；嵌入 Hardware 使 JSON 与清单格式保持扁平。
type InventoryNode struct {
	Hostname string `json:"hostname"`
	Hardware
}

// Inventory 是外部硬件清单的只读快照。
type Inventory struct {
	Nodes     []InventoryNode `json:"nodes"`
	UpdatedAt string          `json:"updated_at"`
}

// NormalizeHost 规范化用于匹配的主机名，保留 FQDN 的所有标签。
func NormalizeHost(host string) string {
	host = strings.TrimSpace(host)
	host = strings.TrimRight(host, ".")
	return strings.ToLower(strings.TrimSpace(host))
}

// LoadInventory 加载大小受限的 JSON 硬件清单。空路径代表未配置清单。
func LoadInventory(path string) (*Inventory, error) {
	if strings.TrimSpace(path) == "" {
		return &Inventory{}, nil
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("打开硬件清单失败: %w", err)
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxInventoryBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取硬件清单失败: %w", err)
	}
	if len(data) > maxInventoryBytes {
		return nil, fmt.Errorf("硬件清单超过 %d 字节限制", maxInventoryBytes)
	}

	var inventory Inventory
	if err := json.Unmarshal(data, &inventory); err != nil {
		return nil, fmt.Errorf("解析硬件清单失败: %w", err)
	}
	for index := range inventory.Nodes {
		node := &inventory.Nodes[index]
		if err := validateHardware(node.Hardware); err != nil {
			return nil, fmt.Errorf("硬件清单节点 %q 无效: %w", node.Hostname, err)
		}
		if node.UpdatedAt == "" {
			node.UpdatedAt = inventory.UpdatedAt
		}
	}
	return &inventory, nil
}

// Lookup 按完整主机名优先、唯一短主机名回退的规则查找硬件信息。
func (inventory *Inventory) Lookup(host string) (Hardware, string) {
	target := NormalizeHost(host)
	if target == "" {
		return Hardware{}, "missing"
	}

	exact := inventory.findBy(func(name string) bool { return NormalizeHost(name) == target })
	if len(exact) == 1 {
		return inventory.hardwareAt(exact[0]), "matched"
	}
	if len(exact) > 1 {
		return Hardware{}, "ambiguous"
	}
	if strings.Contains(target, ".") {
		return Hardware{}, "missing"
	}

	short := inventory.findBy(func(name string) bool { return shortHost(NormalizeHost(name)) == target })
	if len(short) == 1 {
		return inventory.hardwareAt(short[0]), "matched"
	}
	if len(short) > 1 {
		return Hardware{}, "ambiguous"
	}
	return Hardware{}, "missing"
}

func (inventory *Inventory) findBy(match func(string) bool) []int {
	matched := make([]int, 0, 1)
	for index, node := range inventory.Nodes {
		if match(node.Hostname) {
			matched = append(matched, index)
		}
	}
	return matched
}

func (inventory *Inventory) hardwareAt(index int) Hardware {
	hardware := inventory.Nodes[index].Hardware
	hardware.Source = "inventory"
	return hardware
}

func shortHost(host string) string {
	short, _, _ := strings.Cut(host, ".")
	return short
}

func validateHardware(hardware Hardware) error {
	for name, value := range map[string]*int64{
		"physical_cores":      hardware.PhysicalCores,
		"threads":             hardware.Threads,
		"memory_bytes":        hardware.MemoryBytes,
		"system_memory_bytes": hardware.SystemMemoryBytes,
	} {
		if value != nil && *value < 0 {
			return fmt.Errorf("%s 不能为负数", name)
		}
	}
	for _, gpu := range hardware.GPUs {
		if gpu.Count < 0 || (gpu.MemoryBytes != nil && *gpu.MemoryBytes < 0) {
			return fmt.Errorf("GPU 数值不能为负数")
		}
	}
	return nil
}

// HardwareFromAgent 从 Trigger /utils/hardware_info 的响应中提取白名单硬件字段。
func HardwareFromAgent(raw map[string]any) Hardware {
	hardware := Hardware{Source: "agent"}
	hardware.UpdatedAt = knownString(raw["collected_at"])
	cpu := mapValue(raw, "cpu")
	hardware.CPUModel = knownString(cpu["model"])
	hardware.CPUArch = knownString(cpu["architecture"])
	hardware.PhysicalCores = positiveInt64(cpu["cores"])
	hardware.Threads = positiveInt64(cpu["threads"])

	memory := mapValue(raw, "memory")
	hardware.SystemMemoryBytes = gibibytesToBytes(memory["total_gb"])

	gpus := make(map[string]GPU)
	for _, entry := range sliceValue(raw["gpu"]) {
		gpuInfo, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		model := knownString(gpuInfo["model"])
		gpu := gpus[model]
		gpu.Model = model
		gpu.Count++
		if memoryBytes := gibibytesToBytes(gpuInfo["memory_gb"]); memoryBytes != nil {
			if gpu.MemoryBytes == nil || *memoryBytes > *gpu.MemoryBytes {
				gpu.MemoryBytes = memoryBytes
			}
		}
		gpus[model] = gpu
	}
	models := make([]string, 0, len(gpus))
	for model := range gpus {
		models = append(models, model)
	}
	sort.Strings(models)
	for _, model := range models {
		hardware.GPUs = append(hardware.GPUs, gpus[model])
	}
	return hardware
}

func mapValue(raw map[string]any, key string) map[string]any {
	value, _ := raw[key].(map[string]any)
	return value
}

func sliceValue(value any) []any {
	items, _ := value.([]any)
	return items
}

func knownString(value any) string {
	stringValue, ok := value.(string)
	if !ok || strings.EqualFold(strings.TrimSpace(stringValue), "unknown") {
		return ""
	}
	return strings.TrimSpace(stringValue)
}

func positiveInt64(value any) *int64 {
	number, ok := numberValue(value)
	if !ok || number <= 0 || number != math.Trunc(number) || number > math.MaxInt64 {
		return nil
	}
	converted := int64(number)
	return &converted
}

func gibibytesToBytes(value any) *int64 {
	number, ok := numberValue(value)
	if !ok || number <= 0 || number > float64(math.MaxInt64)/(1<<30) {
		return nil
	}
	converted := int64(math.Round(number * (1 << 30)))
	return &converted
}

func numberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, !math.IsNaN(typed) && !math.IsInf(typed, 0)
	case float32:
		converted := float64(typed)
		return converted, !math.IsNaN(converted) && !math.IsInf(converted, 0)
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		converted, err := typed.Float64()
		return converted, err == nil && !math.IsNaN(converted) && !math.IsInf(converted, 0)
	case string:
		converted, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return converted, err == nil && !math.IsNaN(converted) && !math.IsInf(converted, 0)
	default:
		return 0, false
	}
}
