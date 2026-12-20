// OIDC 域：authorization code + PKCE(S256) 轻量客户端，对照 legacy
// backend/auth/oidc.py——public client 不管理 client_secret，身份信任来自
// ID token 的 RS256 验签（oidc_jwks.go）+ state/nonce 双校验。
package auth

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// oidcCacheTTL 对照 Python _CACHE_TTL = 300 秒。
const oidcCacheTTL = 300 * time.Second

// 登录流程哨兵错误（对照 HTTP 400/401 语义）。
var (
	ErrInvalidOIDCState = errors.New("invalid or expired state")
	ErrNonceMismatch    = errors.New("nonce mismatch")
	ErrMissingUsername  = errors.New("id token missing username")
)

// OIDCSettings 对照 get_auth_oidc_settings（public client + PKCE）。
type OIDCSettings struct {
	Issuer      string
	ClientID    string
	RedirectURI string
	Scopes      string
	AdminGroups []string
	Timeout     time.Duration
	// InsecureTLS 零值 false = 校验证书（与 legacy tls_verify 默认 true 一致）；
	// 显式 true 才跳过（对应 JOBLENS_AUTH_OIDC_TLS_VERIFY=false 的内网自签场景）。
	// 不用 TLSVerify bool：其零值 false 会静默关闭校验，漏传即危险默认。
	InsecureTLS bool
}

// TokenClaims 是验签后提取的身份相关 claim。
type TokenClaims struct {
	Subject           string
	PreferredUsername string
	Groups            []string
	Nonce             string
}

// LoginResult 是 OIDC 回调产物（session 由调用方创建，对照 callback 端点）。
type LoginResult struct {
	User     User
	NextPath string
}

// OIDCClient 持有 discovery / JWKS 缓存，并发安全。
type OIDCClient struct {
	s   OIDCSettings
	hc  *http.Client
	mu  sync.Mutex
	d   *discoEntry // discovery 缓存
	jw  *jwksEntry  // JWKS 缓存
	now func() time.Time
}

type discoEntry struct {
	doc       discoveryDoc
	fetchedAt time.Time
}

type jwksEntry struct {
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
}

type discoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

// NewOIDCClient 构造客户端；Timeout 为零时默认 10 秒（对照 Python timeout）。
func NewOIDCClient(s OIDCSettings) *OIDCClient {
	if s.Timeout <= 0 {
		s.Timeout = 10 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if s.InsecureTLS {
		//nolint:gosec // 对照 legacy verify=False：直连内网自签证书场景，显式开启才跳过校验
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &OIDCClient{
		s:   s,
		hc:  &http.Client{Timeout: s.Timeout, Transport: transport},
		now: time.Now,
	}
}

// NewCodeVerifier 对照 Python secrets.token_urlsafe(48)（43+ 字符，RFC 7636 要求）。
func NewCodeVerifier() (string, error) { return tokenURLSafe(48) }

// CodeChallengeS256：base64url(sha256(verifier)) 去填充（无 "="）。
func CodeChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthCodeURL 对照 oidc_login：授权端点取自 discovery（拉取失败回退
// issuer+"/authorize"），S256 challenge 由调用方算好传入。
func (c *OIDCClient) AuthCodeURL(state, nonce, codeChallenge string) string {
	endpoint := c.s.Issuer + "/authorize"
	if doc, err := c.discovery(context.Background()); err == nil && doc.AuthorizationEndpoint != "" {
		endpoint = doc.AuthorizationEndpoint
	}
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {c.s.ClientID},
		"redirect_uri":          {c.s.RedirectURI},
		"scope":                 {c.s.Scopes},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {codeChallenge},
		"code_challenge_method": {"S256"},
	}
	return endpoint + "?" + q.Encode()
}

// Login 对照 oidc_callback：一次性消费 state → 换码验签 → nonce 校验 →
// 构造身份（username 回退链 preferred_username → sub；admin 由组交集决定）。
func (c *OIDCClient) Login(ctx context.Context, s *Store, code, state string) (*LoginResult, error) {
	stored, err := s.ConsumeOIDCState(ctx, state)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, ErrInvalidOIDCState
	}
	claims, err := c.Exchange(ctx, code, stored.CodeVerifier)
	if err != nil {
		return nil, err
	}
	// 对照 Python：期望 nonce 非空时，token 的 nonce 必须缺失或相等
	if stored.Nonce != "" && claims.Nonce != "" && claims.Nonce != stored.Nonce {
		return nil, ErrNonceMismatch
	}
	user := IdentityFromClaims(claims, c.s.AdminGroups)
	if user.Username == "" {
		return nil, ErrMissingUsername
	}
	return &LoginResult{User: user, NextPath: stored.NextPath}, nil
}

// IdentityFromClaims 对照 _identity_from_claims。
func IdentityFromClaims(claims *TokenClaims, adminGroups []string) User {
	isAdmin := intersects(claims.Groups, adminGroups)
	permissions := []string{"joblens:user", "joblens:read"}
	identity := []string{"user"}
	if isAdmin {
		permissions = append(permissions, AdminPermission)
		identity = []string{"admin", "user"}
	}
	username := claims.PreferredUsername
	if username == "" {
		username = claims.Subject
	}
	return User{
		Username:    username,
		Permissions: permissions,
		Groups:      claims.Groups,
		Identity:    identity,
		IsAdmin:     isAdmin,
	}
}

func intersects(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}
