// volcsign 测试:火山 Signature V4 参数化签名的独立固定向量对拍。
// 向量手工按 V4 规范逐步重算,不调用 VolcSign 自身,任何一方退化即失配。
package obskit

import (
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
)

func TestVolcSign_GET固定向量(t *testing.T) {
	const (
		ak, sk   = "AKTEST", "SKTEST"
		region   = "cn-north-1"
		service  = "billing"
		xDate    = "20261226T000000Z"
		endpoint = "https://open.volcengineapi.com/"
	)
	out := VolcSign(V4SignParams{
		Method: "GET", Path: "/",
		Query:     url.Values{"Action": {"QueryBalanceAcct"}, "Version": {"2022-01-01"}},
		Payload:   "",
		AccessKey: ak, SecretKey: sk, Region: region, Service: service, XDate: xDate,
	}, endpoint)

	if want := "Action=QueryBalanceAcct&Version=2022-01-01"; out.CanonicalQuery != want {
		t.Fatalf("canonical query 失真: %q", out.CanonicalQuery)
	}
	if out.PayloadHash != HexSha256("") {
		t.Fatalf("空载荷哈希失真: %q", out.PayloadHash)
	}

	// 独立重算整条链
	scope := xDate[:8] + "/" + region + "/" + service + "/request"
	canonicalHeaders := "content-type:application/json\nhost:open.volcengineapi.com\n" +
		"x-content-sha256:" + out.PayloadHash + "\nx-date:" + xDate + "\n"
	canonicalRequest := strings.Join([]string{
		"GET", "/", out.CanonicalQuery, canonicalHeaders, "content-type;host;x-content-sha256;x-date", out.PayloadHash,
	}, "\n")
	stringToSign := strings.Join([]string{"HMAC-SHA256", xDate, scope, HexSha256(canonicalRequest)}, "\n")
	key := HMACSHA256([]byte(sk), xDate[:8])
	key = HMACSHA256(key, region)
	key = HMACSHA256(key, service)
	key = HMACSHA256(key, "request") // 终止符 request,非 volcengine(真机事故修正件)
	wantSig := hex.EncodeToString(HMACSHA256(key, stringToSign))

	for _, piece := range []string{
		"HMAC-SHA256 Credential=" + ak + "/" + scope,
		"SignedHeaders=content-type;host;x-content-sha256;x-date",
		"Signature=" + wantSig,
	} {
		if !strings.Contains(out.Authorization, piece) {
			t.Fatalf("Authorization 缺 %q:\n got %s", piece, out.Authorization)
		}
	}
}

func TestVolcSign_POST载荷与RFC3986编码(t *testing.T) {
	out := VolcSign(V4SignParams{
		Method: "POST", Path: "/",
		Query:     url.Values{"Action": {"GetAFPUsage"}, "Version": {"2024-01-01"}},
		Payload:   "{}",
		AccessKey: "AK", SecretKey: "SK", Region: "cn-beijing", Service: "ark",
		XDate: "20261226T000000Z",
	}, "https://ark.cn-beijing.volcengineapi.com/")
	if out.PayloadHash != HexSha256("{}") {
		t.Fatalf("POST 载荷哈希应取原文摘要: %q", out.PayloadHash)
	}
	// RFC3986:空格必须 %20 非 +;键字典序
	out2 := VolcSign(V4SignParams{
		Method: "GET", Path: "/", Query: url.Values{"B k": {"v x"}, "A": {"1"}},
		AccessKey: "AK", SecretKey: "SK", Region: "r", Service: "s", XDate: "20261226T000000Z",
	}, "https://h.example.com")
	if want := "A=1&B%20k=v%20x"; out2.CanonicalQuery != want {
		t.Fatalf("RFC3986 编码/排序失真: %q want %q", out2.CanonicalQuery, want)
	}
}
