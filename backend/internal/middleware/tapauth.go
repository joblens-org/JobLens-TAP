// Package middleware TAP 数据面认证中间件（公网发布收敛）。
//
// 规则（设计文档 §5.2）：
//  1. IP 白名单：AllowedCIDRs 非空时必须命中，否则 403（未命中不泄露端点信息）。
//  2. Bearer 访问令牌：Authorization: Bearer <token> 校验 agent_tokens 表，
//     不存在/过期/撤销一律 401。
//
// 客户端 IP 解析：RemoteAddr 不在可信代理内时直接采用；在可信代理内时
// 从右往左取 X-Forwarded-For 第一个非可信 IP（防伪造最右侧可信链）。
package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/share"
)

// TAPAuthDeps TAP 认证中间件依赖。
type TAPAuthDeps struct {
	// Store 元数据存储（读取访问令牌）。nil 时认证 fail-closed（401）。
	Store *store.Store
	// AllowedCIDRs IP 白名单；空表示不限制。
	AllowedCIDRs []*net.IPNet
	// TrustedProxies 可信代理网段；仅当 RemoteAddr 命中时才解析 X-Forwarded-For。
	TrustedProxies []*net.IPNet
	// Touch 成功认证后是否更新 last_used_at（默认 true）。
	Touch func(ctx context.Context, token string) error
}

// ParseCIDRs 解析逗号分隔 CIDR 列表；空白项忽略，非法项返回错误。
func ParseCIDRs(raw string) ([]*net.IPNet, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out []*net.IPNet
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		_, block, err := net.ParseCIDR(part)
		if err != nil {
			return nil, err
		}
		out = append(out, block)
	}
	return out, nil
}

// TAPAuth 返回 TAP 面认证中间件：先 IP 白名单，再 Bearer 访问令牌。
func TAPAuth(deps TAPAuthDeps) gin.HandlerFunc {
	touch := deps.Touch
	if touch == nil && deps.Store != nil {
		touch = deps.Store.TouchAgentToken
	}
	return func(c *gin.Context) {
		if len(deps.AllowedCIDRs) > 0 {
			ip := clientIP(c, deps.TrustedProxies)
			if ip == nil || !ipInAny(ip, deps.AllowedCIDRs) {
				slog.Warn("tap auth rejected: ip not allowed",
					"client_ip", clientIPText(c),
					"path", c.Request.URL.Path,
				)
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"code":    http.StatusForbidden,
					"message": "ip not allowed",
				})
				return
			}
		}

		token := bearerToken(c)
		if token == "" || deps.Store == nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"code":    http.StatusUnauthorized,
				"message": "missing or invalid access token",
			})
			return
		}
		row, err := deps.Store.GetAgentTokenByToken(c.Request.Context(), token)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				c.Abort()
				return
			}
			slog.Error("tap auth lookup failed", "error", err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"code":    http.StatusInternalServerError,
				"message": "internal error",
			})
			return
		}
		if !share.AgentTokenValid(row) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"code":    http.StatusUnauthorized,
				"message": "missing or invalid access token",
			})
			return
		}
		if touch != nil {
			if err := touch(c.Request.Context(), token); err != nil {
				slog.Warn("tap auth touch failed", "error", err)
			}
		}
		c.Next()
	}
}

// bearerToken 解析 Authorization: Bearer <token>（大小写不敏感前缀）。
func bearerToken(c *gin.Context) string {
	header := c.GetHeader("Authorization")
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}

// clientIP 解析真实客户端 IP（可信代理链见包注释）。
func clientIP(c *gin.Context, trusted []*net.IPNet) net.IP {
	host, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil {
		host = c.Request.RemoteAddr
	}
	remote := net.ParseIP(strings.TrimSpace(host))
	if remote == nil {
		return nil
	}
	if !ipInAny(remote, trusted) {
		return remote
	}
	parts := strings.Split(c.GetHeader("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := net.ParseIP(strings.TrimSpace(parts[i]))
		if ip == nil {
			continue
		}
		if !ipInAny(ip, trusted) {
			return ip
		}
	}
	return remote
}

// clientIPText 仅用于日志的诊断文本（沿用 Gin 的 ClientIP 语义）。
func clientIPText(c *gin.Context) string {
	return c.ClientIP()
}

// ipInAny 判断 IP 是否命中任一网段（空列表恒 false）。
func ipInAny(ip net.IP, blocks []*net.IPNet) bool {
	for _, block := range blocks {
		if block.Contains(ip) {
			return true
		}
	}
	return false
}
