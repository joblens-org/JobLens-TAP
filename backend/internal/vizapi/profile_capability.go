package vizapi

// publicProfileCapabilities is the stable Agent-facing vocabulary.  Node
// recipes remain private: a node may expose fewer entries, but it cannot make
// arbitrary collector parameters part of the MCP contract.
var publicProfileCapabilities = map[string]map[string]any{
	"point-getrusage": {
		"preset": "point-getrusage", "unit": "hits", "kind": "counter",
		"coverage": "verified members", "quality_issues": []string{"no_hits", "partial_coverage"},
	},
	"span-wall": {
		"preset": "span-wall", "unit": "nanoseconds", "kind": "completed spans",
		"coverage": "completed strict spans", "quality_issues": []string{"open_interval", "partial_coverage"},
	},
	"file-io": {
		"preset": "file-io", "unit": "bytes", "kind": "sampled operations",
		"coverage": "sampled completed I/O", "quality_issues": []string{"producer_loss", "partial_coverage"},
	},
	"on-cpu": {
		"preset": "on-cpu", "unit": "samples", "kind": "folded stack samples",
		"coverage": "CPU-clock samples", "quality_issues": []string{"producer_loss", "no_public_hotspots"},
	},
	"off-cpu": {
		"preset": "off-cpu", "unit": "nanoseconds", "kind": "completed wait time",
		"coverage": "completed waits", "quality_issues": []string{"producer_loss", "open_interval", "no_public_hotspots"},
	},
}

func publicProfileCapability(name string) (map[string]any, bool) {
	value, ok := publicProfileCapabilities[name]
	if !ok {
		return nil, false
	}
	copy := make(map[string]any, len(value))
	for key, item := range value {
		copy[key] = item
	}
	return copy, true
}
