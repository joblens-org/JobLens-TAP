package scheduler

import (
	"fmt"
	"strconv"
	"strings"
)

// 展开预算防止畸形调度响应导致节点笛卡尔积耗尽内存。
const adminMaxExpandedHosts = 100000

func expandAdminHostlist(value string) ([]string, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "(null)" || value == "None" {
		return []string{}, nil
	}
	groups := []string{}
	start, depth := 0, 0
	for index, char := range value {
		switch char {
		case '[':
			depth++
			if depth > 1 {
				return nil, fmt.Errorf("invalid scheduler hostlist")
			}
		case ']':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("invalid scheduler hostlist")
			}
		case ',':
			if depth == 0 {
				groups = append(groups, value[start:index])
				start = index + 1
			}
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("invalid scheduler hostlist")
	}
	groups = append(groups, value[start:])
	nodes := []string{}
	for _, group := range groups {
		expanded, err := expandAdminHostGroup(strings.TrimSpace(group))
		if err != nil {
			return nil, err
		}
		if len(nodes)+len(expanded) > adminMaxExpandedHosts {
			return nil, fmt.Errorf("scheduler hostlist exceeds expansion limit")
		}
		nodes = append(nodes, expanded...)
	}
	return adminUniqueStrings(nodes), nil
}

// ExpandHostlist 展开调度器 hostlist（Slurm 压缩节点列表，如 "gpu[035,042],node01"），
// 供采集直连路径按真实节点逐个下发；空值返回空切片，展开预算与 Admin 快照一致。
func ExpandHostlist(value string) ([]string, error) {
	return expandAdminHostlist(value)
}

func expandAdminHostGroup(value string) ([]string, error) {
	open := strings.IndexByte(value, '[')
	if open < 0 {
		if value == "" || strings.ContainsAny(value, "] \t\n@") {
			return nil, fmt.Errorf("invalid scheduler hostname")
		}
		return []string{value}, nil
	}
	close := strings.IndexByte(value[open+1:], ']')
	if close < 0 {
		return nil, fmt.Errorf("invalid scheduler hostlist")
	}
	close += open + 1
	parts := strings.Split(value[open+1:close], ",")
	values := []string{}
	for _, part := range parts {
		low, high, isRange := strings.Cut(part, "-")
		first, err := strconv.ParseUint(low, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid scheduler host range")
		}
		last := first
		if isRange {
			last, err = strconv.ParseUint(high, 10, 32)
			if err != nil || last < first {
				return nil, fmt.Errorf("invalid scheduler host range")
			}
		}
		if last-first+1 > uint64(adminMaxExpandedHosts-len(values)) {
			return nil, fmt.Errorf("scheduler hostlist exceeds expansion limit")
		}
		width := 0
		if strings.HasPrefix(low, "0") {
			width = len(low)
		}
		for number := first; number <= last; number++ {
			values = append(values, fmt.Sprintf("%0*d", width, number))
		}
	}
	result := []string{}
	for _, item := range values {
		nodes, err := expandAdminHostGroup(value[:open] + item + value[close+1:])
		if err != nil {
			return nil, err
		}
		if len(result)+len(nodes) > adminMaxExpandedHosts {
			return nil, fmt.Errorf("scheduler hostlist exceeds expansion limit")
		}
		result = append(result, nodes...)
	}
	return result, nil
}
