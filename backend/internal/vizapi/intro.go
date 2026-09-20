package vizapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/viz/share"
)

// dataIntro 字段释义文档（公网收敛后迁入访问令牌面，须凭证访问；
// 响应不再公开缓存，避免代理跨用户共享）。
func (h *shareHandler) dataIntro(c *gin.Context) {
	h.etagJSONResponse(c, share.DataIntro(), "private, no-store")
}

// dataIntroVersion 对齐 get_data_intro_version（share.py:49-60）：字段释义文档
// 版本探针（Agent 每次使用前比对，一致则沿用缓存）。
func (h *shareHandler) dataIntroVersion(c *gin.Context) {
	h.etagJSONResponse(c, map[string]any{
		"document": "data-intro",
		"version":  share.DataIntroVersion,
	}, "no-cache")
}

// etagJSONResponse 对齐 _etag_response（share.py:34-40）：写 ETag/Cache-Control，
// If-None-Match 命中时返回 304（不写正文）。
func (h *shareHandler) etagJSONResponse(c *gin.Context, content any, cacheControl string) {
	etag := `"` + share.DataIntroVersion + `"`
	c.Header("Cache-Control", cacheControl)
	c.Header("ETag", etag)
	if c.GetHeader("If-None-Match") == etag {
		c.Status(http.StatusNotModified)
		return
	}
	c.JSON(http.StatusOK, content)
}
