// 快照验签公钥来源：锦官 JWKS 按 kid 缓存，静态 PEM 仅作显式 pin。
// 拉取与 RSA 解析走 internal/jwks 公共层(PolicyRSAMin2048);本文件只保留缓存壳
// (TTL + 未知 kid 限速强制刷新 + 拉取失败回退陈旧键集)。
package control

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/solvela/muniu/internal/jwks"
)

const (
	jwksTTL          = 5 * time.Minute
	jwksForceRefresh = 30 * time.Second
)

// KeySource 按快照签名 kid 解析 RSA 公钥；kid 为空时返回全部已发布公钥。
type KeySource interface {
	Key(ctx context.Context, keyID string) (*rsa.PublicKey, error)
	Keys(ctx context.Context) ([]*rsa.PublicKey, error)
}

// StaticKeySource 显式 pin 单公钥，不随锦官轮换变化。
type StaticKeySource struct {
	PublicKey *rsa.PublicKey
}

// Key 返回静态 pin；kid 仅用于契约提示，不参与选择。
func (s StaticKeySource) Key(_ context.Context, _ string) (*rsa.PublicKey, error) {
	if s.PublicKey == nil {
		return nil, errors.New("control: 快照验签公钥未配置")
	}
	return s.PublicKey, nil
}

// Keys 返回唯一静态公钥。
func (s StaticKeySource) Keys(ctx context.Context) ([]*rsa.PublicKey, error) {
	key, err := s.Key(ctx, "")
	if err != nil {
		return nil, err
	}
	return []*rsa.PublicKey{key}, nil
}

// JWKSKeySource 拉取并缓存锦官 JWKS；未知 kid 触发限速强制刷新。
type JWKSKeySource struct {
	URL    string
	Client *http.Client // nil = jwks.Fetch 缺省 client(10s 超时,不跟随重定向)

	mu       sync.Mutex
	keys     map[string]*rsa.PublicKey
	loadedAt time.Time
	forcedAt time.Time
}

// NewJWKSKeySource 构造 JWKS 公钥源；传输策略由 jwks.Fetch 缺省承担。
func NewJWKSKeySource(url string) *JWKSKeySource {
	return &JWKSKeySource{URL: url}
}

// Key 按 kid 选公钥；缓存未命中时强制刷新一次。
func (s *JWKSKeySource) Key(ctx context.Context, keyID string) (*rsa.PublicKey, error) {
	if strings.TrimSpace(keyID) == "" {
		return nil, errors.New("control: 快照缺少 X-Jinguan-Key-Id")
	}
	keys, err := s.load(ctx, false)
	if err != nil {
		return nil, err
	}
	if key, ok := keys[keyID]; ok {
		return key, nil
	}
	keys, err = s.load(ctx, true)
	if err != nil {
		return nil, err
	}
	key, ok := keys[keyID]
	if !ok {
		return nil, fmt.Errorf("control: 快照签名 kid 未知: %s", keyID)
	}
	return key, nil
}

// Keys 返回全部已发布公钥，供无 kid 的 last-known 校验。
func (s *JWKSKeySource) Keys(ctx context.Context) ([]*rsa.PublicKey, error) {
	keys, err := s.load(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]*rsa.PublicKey, 0, len(keys))
	for _, key := range keys {
		out = append(out, key)
	}
	return out, nil
}

func (s *JWKSKeySource) load(ctx context.Context, force bool) (map[string]*rsa.PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.keys != nil && !force && now.Sub(s.loadedAt) < jwksTTL {
		return s.keys, nil
	}
	if s.keys != nil && force && now.Sub(s.forcedAt) < jwksForceRefresh {
		return s.keys, nil
	}
	if force {
		s.forcedAt = now
	}
	fetched, err := s.fetch(ctx)
	if err != nil {
		if s.keys != nil {
			return s.keys, nil
		}
		return nil, err
	}
	s.keys = fetched
	s.loadedAt = now
	return fetched, nil
}

func (s *JWKSKeySource) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	raw, err := jwks.Fetch(ctx, s.Client, s.URL)
	if err != nil {
		return nil, fmt.Errorf("control: 拉取 JWKS: %w", err)
	}
	return parseJWKS(raw)
}

// parseJWKS 解析为 kid → RSA 公钥表:仅接受 RSA 键且模长 ≥2048(PolicyRSAMin2048),
// 任一条目构造失败整包拒绝(签名权威单侧可控,坏键不得静默降级),空键集显式报错。
func parseJWKS(raw []byte) (map[string]*rsa.PublicKey, error) {
	doc, err := jwks.ParseDocument(raw)
	if err != nil {
		return nil, err
	}
	keys := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, entry := range doc.Keys {
		if entry.Kty != "RSA" || strings.TrimSpace(entry.Kid) == "" {
			continue
		}
		key, kerr := jwks.RSAPublicKey(entry.Kid, entry.N, entry.E, jwks.PolicyRSAMin2048())
		if kerr != nil {
			return nil, kerr
		}
		keys[entry.Kid] = key
	}
	if len(keys) == 0 {
		return nil, errors.New("control: JWKS 没有可用的 RSA 公钥")
	}
	return keys, nil
}
