// Package share 是分享 / Agent 面的共享逻辑层（Phase 3 Task 8）。
//
// 移植权威：
//   - legacy/backend/share/service.py — token 有效性判定、对外 URL 构建、幂等创建分享
//   - legacy/backend/share/relay.py   — 数据中转的 TTL/LRU 缓存与聚合（本文档中
//     已按计划合并为「单条 PIT 流消费」，见 relay.go 文件头）
//   - legacy/backend/share/intro.py   — 中英双语字段释义文档与内容版本（SHA-256 前缀）
//   - legacy/backend/share/guide.py   — 内嵌 token 的 Agent 使用指南纯文本
//   - legacy/backend/api/stream_availability.py — 可用性探测
//
// 本包只做进程内纯逻辑与文档构建，不依赖 gin；HTTP 端点位于 internal/vizapi。
package share

import (
	"bytes"
	"crypto/sha256"
	_ "embed" // 嵌入静态文档
	"encoding/hex"
	"encoding/json"

	"github.com/joblens/tap/internal/version"
)

// dataIntroJSON 是中英双语字段释义文档。内容版本由解析后的规范 JSON 计算，
// 文件自身无需承担运行时渲染逻辑。文档内的发布基线用 {{BASELINE}} 占位，
// 由 internal/version 的单一来源在加载时替换。
//
//go:embed data_intro.json
var dataIntroJSON []byte

// introBaselinePlaceholder 是文档内发布基线占位符（唯一来源见 internal/version）。
const introBaselinePlaceholder = "{{BASELINE}}"

// dataIntroRendered 是替换发布基线占位符后的文档字节（供解析与内容版本计算）。
var dataIntroRendered = bytes.ReplaceAll(dataIntroJSON, []byte(introBaselinePlaceholder), []byte(version.Baseline))

// dataIntroDoc 是解析后的文档（只读；调用方不得修改）。
var dataIntroDoc map[string]any

type dataIntroLocale struct {
	Collection string `json:"collection"`
}

type dataIntroSourceDocument struct {
	ZH dataIntroLocale `json:"zh"`
}

var dataIntroSource dataIntroSourceDocument

func init() {
	if err := json.Unmarshal(dataIntroRendered, &dataIntroDoc); err != nil {
		panic("share: 解析内嵌 data_intro.json 失败: " + err.Error())
	}
	if err := json.Unmarshal(dataIntroRendered, &dataIntroSource); err != nil {
		panic("share: 解析指南字段口径失败: " + err.Error())
	}
	DataIntroVersion = IntroVersion(dataIntroDoc)
}

// DataIntro 返回中英双语字段释义文档（zh/en/endpoints 三键）。
//
// 文档为包级只读值：调用方只读访问，禁止原地修改（测试如需变更请自行深拷贝）。
func DataIntro() map[string]any {
	return dataIntroDoc
}

// DataIntroVersion 是文档内容版本：规范 JSON 的 SHA-256 前 16 位十六进制。
//
// 版本只随文档内容变化，与进程重启、时间无关；Agent 缓存版本号即可判断本地
// 文档是否过期（当前端点为 /api/v2/agent/{token}/data-intro/version）。
// 在 init() 中赋值（依赖内嵌 JSON 已完成解析）。
var DataIntroVersion string

// IntroVersion 计算释义文档的内容版本（对齐 legacy share.intro.intro_version）：
// 规范 JSON = 键排序 + 无多余空白 + 非 ASCII 原样 + 不转义 HTML 特殊字符。
//
// Go 的 encoding/json 默认转义 < > &（HTML 安全），与 Python 的
// ensure_ascii=False 不一致；这里显式关闭，否则版本号会与 Python 端漂移
// （文档内含 /proc/<pid>/ 等尖括号文本）。
func IntroVersion(payload any) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	// 映射键由 encoding/json 按字典序输出，等价 Python 的 sort_keys=True；
	// Encode 会追加换行，去掉以对齐 separators=(",",":") 的紧凑形态。
	if err := encoder.Encode(payload); err != nil {
		return ""
	}
	canonical := bytes.TrimRight(buf.Bytes(), "\n")
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])[:16]
}

// embeddedIntroVersion 是内嵌文档（替换发布基线后）原始字节的 SHA-256 前缀，
// 与 DataIntroVersion（解析后规范 JSON 的哈希）应相等：文件保持紧凑规范形态。
func embeddedIntroVersion() string {
	sum := sha256.Sum256(bytes.TrimSuffix(dataIntroRendered, []byte("\n")))
	return hex.EncodeToString(sum[:])[:16]
}
