// Package jwks 提供 JWKS 文档拉取与公钥构造的纯函数层:RSA/EC 解析与键强度策略单源。
// oidc(联邦验签,RSA 或 EC)与 control(快照验签,仅 RSA 且 ≥2048)各自保留缓存壳
// (两处 TTL/强制刷新/陈旧回退语义有差异,强行并壳会改变行为),只共享本包的拉取与解析。
// 仅依赖 stdlib;oidc/control → jwks 单向,jwks 不反向感知任何消费方。
package jwks

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"time"
)

// MaxDocumentBytes 单文档读取上限:JWKS 端点不该有兆级响应,超限截断即解析失败。
const MaxDocumentBytes = 1 << 20

// Fetch 拉取 JWKS 文档:Accept JSON、非 200 报错、限长读取。client 为 nil 时用
// 10s 超时且不跟随重定向(注入 client 时调用方的传输策略生效,本包不覆盖)。
func Fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	if client == nil {
		client = &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("jwks: 构造请求: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("jwks: 拉取: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jwks: 端点返回 %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxDocumentBytes))
	if err != nil {
		return nil, fmt.Errorf("jwks: 读取: %w", err)
	}
	return raw, nil
}

// Entry JWKS 单键条目的解析所需字段子集;kty 不识别的条目由调用方按各自策略跳过。
type Entry struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// Document JWKS 文档形态。
type Document struct {
	Keys []Entry `json:"keys"`
}

// ParseDocument 解析 JWKS JSON;非 JSON 按错误返回(宁可拒绝整个文档,不猜半截键集)。
func ParseDocument(raw []byte) (Document, error) {
	var doc Document
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Document{}, fmt.Errorf("jwks: JSON 非法: %w", err)
	}
	return doc, nil
}

// Policy 键强度与类型策略:两处消费方各选其一,构造器按策略拒绝不合键。
type Policy struct {
	// RSAMinBits RSA 最小模长;0 = 不限(联邦 RP 不控制 IdP 键配置,弱键由验签失败兜底)。
	RSAMinBits int
	// AcceptEC 是否接受 EC(P-256/384/521)公钥。
	AcceptEC bool
}

// PolicyRSAMin2048 快照验签策略:仅 RSA 且模长 ≥2048(签名权威单侧可控,弱键即整包拒绝)。
func PolicyRSAMin2048() Policy { return Policy{RSAMinBits: 2048} }

// PolicyRSAOrEC 联邦 OIDC 策略:RSA 任意强度或 EC 三曲线(IdP 键配置不受 RP 控制)。
func PolicyRSAOrEC() Policy { return Policy{AcceptEC: true} }

// RSAPublicKey 由 n/e(b64url)构造 RSA 公钥;模长低于 p.RSAMinBits(非零时)或指数
// 超出 int64 值域按错误拒绝,kid 进错误定位条目。
func RSAPublicKey(kid, nB64, eB64 string, p Policy) (*rsa.PublicKey, error) {
	nb, err := base64.RawURLEncoding.DecodeString(nB64)
	if err != nil || len(nb) == 0 {
		return nil, fmt.Errorf("jwks: kid=%s 的 n 非法", kid)
	}
	eb, err := base64.RawURLEncoding.DecodeString(eB64)
	if err != nil || len(eb) == 0 {
		return nil, fmt.Errorf("jwks: kid=%s 的 e 非法", kid)
	}
	modulus := new(big.Int).SetBytes(nb)
	exponent := new(big.Int).SetBytes(eb)
	if !exponent.IsInt64() || (p.RSAMinBits > 0 && modulus.BitLen() < p.RSAMinBits) {
		return nil, fmt.Errorf("jwks: kid=%s 的 RSA 公钥强度非法", kid)
	}
	return &rsa.PublicKey{N: modulus, E: int(exponent.Int64())}, nil
}

// ECPublicKey 由 crv/x/y(b64url)构造 EC 公钥(P-256/384/521):坐标左补齐成未压缩点后
// 经 stdlib 构造(Go 1.27 裸坐标构造已弃用)。不支持曲线或坐标非法返回 false,
// 由调用方按宽松策略跳过(联邦 JWKS 常含非签名用途条目,跳过不是安全事件)。
func ECPublicKey(crv, xB64, yB64 string) (crypto.PublicKey, bool) {
	curve := ecCurve(crv)
	if curve == nil {
		return nil, false
	}
	xb, err1 := base64.RawURLEncoding.DecodeString(xB64)
	yb, err2 := base64.RawURLEncoding.DecodeString(yB64)
	if err1 != nil || err2 != nil {
		return nil, false
	}
	size := (curve.Params().BitSize + 7) / 8
	if len(xb) > size || len(yb) > size {
		return nil, false
	}
	buf := make([]byte, 0, 1+2*size)
	buf = append(buf, 4)
	buf = appendLeftPadded(buf, xb, size)
	buf = appendLeftPadded(buf, yb, size)
	pub, err := ecdsa.ParseUncompressedPublicKey(curve, buf)
	if err != nil {
		return nil, false
	}
	return pub, true
}

// PublicKey 按 kty 分派构造公钥(宽松出口,构造失败一律 false 由调用方跳过):
// RSA 走 RSAPublicKey 的强度策略,EC 受 p.AcceptEC 闸门控制。
func PublicKey(e Entry, p Policy) (crypto.PublicKey, bool) {
	switch e.Kty {
	case "RSA":
		key, err := RSAPublicKey(e.Kid, e.N, e.E, p)
		if err != nil {
			return nil, false
		}
		return key, true
	case "EC":
		if !p.AcceptEC {
			return nil, false
		}
		return ECPublicKey(e.Crv, e.X, e.Y)
	}
	return nil, false
}

func appendLeftPadded(dst, src []byte, size int) []byte {
	for i := size - len(src); i > 0; i-- {
		dst = append(dst, 0)
	}
	return append(dst, src...)
}

func ecCurve(crv string) elliptic.Curve {
	switch crv {
	case "P-256":
		return elliptic.P256()
	case "P-384":
		return elliptic.P384()
	case "P-521":
		return elliptic.P521()
	}
	return nil
}
