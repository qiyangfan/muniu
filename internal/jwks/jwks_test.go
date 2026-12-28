// 公共 JWKS 层契约:键强度策略、RSA/EC 构造与文档拉取;两处消费方(oidc 联邦宽松语义 /
// control 快照严格语义)的行为等价性由各自集成测试守住,本层锁死共享原语的判定边界。
package jwks

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRSAPublicKey_强度策略 min-2048 策略下弱键/坏指数整包拒绝,不限策略下弱键放行
// (联邦 RP 不控制 IdP 键配置,弱键由验签失败兜底)。
func TestRSAPublicKey_强度策略(t *testing.T) {
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	strong, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	weakN := base64.RawURLEncoding.EncodeToString(weak.N.Bytes())
	weakE := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(weak.E)).Bytes())
	strongN := base64.RawURLEncoding.EncodeToString(strong.N.Bytes())

	if _, err := RSAPublicKey("k", strongN, weakE, PolicyRSAMin2048()); err != nil {
		t.Fatalf("2048 位键应通过: %v", err)
	}
	if _, err := RSAPublicKey("k", weakN, weakE, PolicyRSAMin2048()); err == nil {
		t.Fatal("1024 位键在 min-2048 策略下必须拒绝")
	}
	// 同一弱键在联邦策略(minBits=0)下放行——语义分叉点,行为等价性依赖此边界
	if key, err := RSAPublicKey("k", weakN, weakE, PolicyRSAOrEC()); err != nil || key.N.BitLen() != 1024 {
		t.Fatalf("联邦策略下弱键应放行: %v bitlen=%d", err, keyBitLen(key))
	}
	// 指数超 int64 值域必须拒绝(两策略一致)
	hugeE := base64.RawURLEncoding.EncodeToString(new(big.Int).Lsh(big.NewInt(1), 128).Bytes())
	if _, err := RSAPublicKey("k", strongN, hugeE, PolicyRSAOrEC()); err == nil {
		t.Fatal("指数超 int64 必须拒绝")
	}
	if _, err := RSAPublicKey("k", "!!不是b64!!", weakE, PolicyRSAMin2048()); err == nil {
		t.Fatal("n 非法必须拒绝")
	}
}

func keyBitLen(key *rsa.PublicKey) int {
	if key == nil {
		return -1
	}
	return key.N.BitLen()
}

// TestECPublicKey_曲线与坐标 P-256 往返、坏曲线/坏坐标跳过(宽松出口,非安全事件)。
func TestECPublicKey_曲线与坐标(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := key.PublicKey.Bytes() // SEC1 未压缩点:0x04 || X || Y
	if err != nil {
		t.Fatal(err)
	}
	size := (key.Curve.Params().BitSize + 7) / 8
	x := base64.RawURLEncoding.EncodeToString(raw[1 : 1+size])
	y := base64.RawURLEncoding.EncodeToString(raw[1+size : 1+2*size])

	pub, ok := ECPublicKey("P-256", x, y)
	if !ok {
		t.Fatal("P-256 合法坐标应构造成功")
	}
	ecPub, isEC := pub.(*ecdsa.PublicKey)
	if !isEC || ecPub.Curve != elliptic.P256() {
		t.Fatalf("应得 P-256 公钥: %T", pub)
	}
	if _, ok := ECPublicKey("P-999", x, y); ok {
		t.Fatal("不支持曲线应跳过")
	}
	if _, ok := ECPublicKey("P-256", "!!", y); ok {
		t.Fatal("坐标非法应跳过")
	}
}

// TestPublicKey_分派与EC闸门 AcceptEC=false 时 EC 条目跳过,不构造(快照验签只认 RSA)。
func TestPublicKey_分派与EC闸门(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := ecKey.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	size := (ecKey.Curve.Params().BitSize + 7) / 8
	ecJWK := map[string]any{
		"kty": "EC", "kid": "ec-1", "crv": "P-256",
		"x": base64.RawURLEncoding.EncodeToString(point[1 : 1+size]),
		"y": base64.RawURLEncoding.EncodeToString(point[1+size : 1+2*size]),
	}
	doc, err := json.Marshal(map[string]any{
		"keys": []any{
			map[string]any{"kty": "oct", "kid": "sym"}, // 非对称外条目跳过
			ecJWK,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := PublicKey(parsed.Keys[0], PolicyRSAMin2048()); ok {
		t.Fatal("oct 条目必须跳过")
	}
	if _, ok := PublicKey(parsed.Keys[1], PolicyRSAMin2048()); ok {
		t.Fatal("AcceptEC=false 时 EC 条目必须跳过")
	}
	if _, ok := PublicKey(parsed.Keys[1], PolicyRSAOrEC()); !ok {
		t.Fatal("AcceptEC=true 时 EC 条目应构造成功")
	}
	if _, err := ParseDocument([]byte("不是 JSON")); err == nil {
		t.Fatal("非法 JSON 必须报错")
	}
}

// TestFetch_状态与缺省client 200 读体、非 200 报错;nil client 走 10s 缺省且不跟随重定向。
func TestFetch_状态与缺省client(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			if r.Header.Get("Accept") != "application/json" {
				t.Errorf("必须携带 Accept: application/json")
			}
			_, _ = w.Write([]byte(`{"keys":[]}`))
		case "/redirect":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ctx := context.Background()

	raw, err := Fetch(ctx, nil, srv.URL+"/ok")
	if err != nil || string(raw) != `{"keys":[]}` {
		t.Fatalf("200 应读体: %v %s", err, raw)
	}
	if _, err := Fetch(ctx, nil, srv.URL+"/missing"); err == nil {
		t.Fatal("404 必须报错")
	}
	// 不跟随重定向:302 的非 200 响应直接报错,不落到 /ok
	if _, err := Fetch(ctx, nil, srv.URL+"/redirect"); err == nil {
		t.Fatal("重定向必须按非 200 拒绝(不跟随)")
	}
}
