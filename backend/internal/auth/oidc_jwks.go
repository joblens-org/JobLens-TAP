// OIDC 元数据获取与 ID token 验签：discovery / JWKS 缓存（TTL 300s）、
// 授权码交换、RS256 验签 + iss/aud/exp/sub 校验，对照 oidc.py 的
// _fetch_discovery / _fetch_jwks / _exchange_code / _verify_id_token / _pick_jwk。
package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

// discovery 拉取（带缓存）/.well-known/openid-configuration。
func (c *OIDCClient) discovery(ctx context.Context) (discoveryDoc, error) {
	c.mu.Lock()
	if c.d != nil && c.now().Sub(c.d.fetchedAt) < oidcCacheTTL {
		doc := c.d.doc
		c.mu.Unlock()
		return doc, nil
	}
	c.mu.Unlock()

	var doc discoveryDoc
	if err := c.getJSON(ctx, c.s.Issuer+"/.well-known/openid-configuration", &doc); err != nil {
		return doc, fmt.Errorf("oidc discovery: %w", err)
	}
	c.mu.Lock()
	c.d = &discoEntry{doc: doc, fetchedAt: c.now()}
	c.mu.Unlock()
	return doc, nil
}

// fetchJWKS 强制拉取 JWKS 并重建 kid → 公钥映射。
func (c *OIDCClient) fetchJWKS(ctx context.Context, jwksURI string) error {
	var doc struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := c.getJSON(ctx, jwksURI, &doc); err != nil {
		return fmt.Errorf("oidc jwks: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || k.Kid == "" {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil || len(n) == 0 || len(e) == 0 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	c.mu.Lock()
	c.jw = &jwksEntry{keys: keys, fetchedAt: c.now()}
	c.mu.Unlock()
	return nil
}

// jwksKey 按 kid 选择验签公钥；缓存 miss 时强制刷新一次（密钥刚轮换场景，
// 对照 _pick_jwk 的二次查找）。
func (c *OIDCClient) jwksKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	c.mu.Lock()
	cached := c.jw
	c.mu.Unlock()
	if cached != nil && c.now().Sub(cached.fetchedAt) < oidcCacheTTL {
		if key, ok := cached.keys[kid]; ok {
			return key, nil
		}
	}
	doc, err := c.discovery(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.fetchJWKS(ctx, doc.JWKSURI); err != nil {
		return nil, err
	}
	c.mu.Lock()
	fresh := c.jw
	c.mu.Unlock()
	if fresh != nil {
		if key, ok := fresh.keys[kid]; ok {
			return key, nil
		}
	}
	return nil, fmt.Errorf("unable to match signing key kid %q", kid)
}

// Exchange 对照 _exchange_code + _verify_id_token：授权码换 token 并验签，
// 返回身份 claims（nonce 校验在 Login，因其期望值存于 OIDC state）。
func (c *OIDCClient) Exchange(ctx context.Context, code, codeVerifier string) (*TokenClaims, error) {
	doc, err := c.discovery(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.s.RedirectURI},
		"client_id":     {c.s.ClientID},
		"code_verifier": {codeVerifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, doc.TokenEndpoint,
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("oidc token exchange: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // 只读响应
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidc token exchange: status %d", resp.StatusCode)
	}
	var tokenSet struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tokenSet); err != nil {
		return nil, fmt.Errorf("oidc token decode: %w", err)
	}
	return c.verifyIDToken(ctx, tokenSet.IDToken)
}

// verifyIDToken：RS256 验签 + iss/aud/exp 校验 + require exp/iss/aud/sub（对照 _verify_id_token）。
func (c *OIDCClient) verifyIDToken(ctx context.Context, idToken string) (*TokenClaims, error) {
	parsed, err := jwt.Parse(idToken, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return c.jwksKey(ctx, kid)
	},
		jwt.WithValidMethods([]string{"RS256"}), // 拒绝 alg=none 与算法混淆
		jwt.WithIssuer(c.s.Issuer),
		jwt.WithAudience(c.s.ClientID),
		jwt.WithExpirationRequired(),
	)
	if err != nil || !parsed.Valid {
		return nil, fmt.Errorf("id_token validation failed: %w", err)
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return nil, errors.New("id_token claims malformed")
	}
	out := &TokenClaims{
		Subject: stringClaim(claims, "sub"),
		Nonce:   stringClaim(claims, "nonce"),
		Groups:  stringSliceClaim(claims, "groups"),
	}
	out.PreferredUsername = stringClaim(claims, "preferred_username")
	if out.Subject == "" {
		return nil, errors.New("id_token missing sub claim")
	}
	return out, nil
}

func (c *OIDCClient) getJSON(ctx context.Context, uri string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // 只读响应
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.Unmarshal(body, v)
}

func stringClaim(claims jwt.MapClaims, key string) string {
	v, _ := claims[key].(string)
	return v
}

func stringSliceClaim(claims jwt.MapClaims, key string) []string {
	raw, ok := claims[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
