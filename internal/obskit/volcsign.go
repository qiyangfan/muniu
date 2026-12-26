package obskit

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
)

// V4SignParams 火山引擎 Signature V4 参数化签名输入。两侧消费方(balance 账务 / quota AFP)
// 只声明差异(方法/载荷/作用域/查询),签名骨架在此单源。
type V4SignParams struct {
	Method    string     // HTTP 方法(GET/POST)
	Path      string     // canonical path,火山 OpenAPI 固定 "/"
	Query     url.Values // 业务查询(Action/Version 等)
	Payload   string     // 请求体原文("" 或 "{}");其 SHA-256 即 x-content-sha256
	AccessKey string
	SecretKey string
	Region    string
	Service   string
	XDate     string // UTC 基本格式 "20060102T150405Z"
}

// V4SignedOutput V4 签名产物:请求头三件套与授权头值,消费方原样 Set 即可。
type V4SignedOutput struct {
	XDate          string
	PayloadHash    string
	Authorization  string // "HMAC-SHA256 Credential=…, SignedHeaders=…, Signature=…"
	CanonicalQuery string // 已排序编码的查询串,拼接 endpoint 用
}

// volcSignedHeaders 参与签名的头集合,两侧一致(火山 OpenAPI 固定四头)。
const volcSignedHeaders = "content-type;host;x-content-sha256;x-date"

// VolcSign 火山 Signature V4 参数化签名:canonical request → string-to-sign →
// 派生密钥链 → HMAC。host 从 baseURL 提取(保留端口)。
// 密钥链终止符 "request":按官方 volc-sdk-golang base/sign.go signingKeyV4 对拍修正,
// 旧实现误用 "volcengine" 曾致 2026-10-30 真机 SignatureDoesNotMatch(见 balance/volc.go 历史)。
func VolcSign(p V4SignParams, baseURL string) V4SignedOutput {
	payloadHash := HexSha256(p.Payload)
	host := HostOf(baseURL)
	canonicalQuery := volcCanonicalQuery(p.Query)
	canonicalHeaders := "content-type:application/json\n" +
		"host:" + host + "\n" +
		"x-content-sha256:" + payloadHash + "\n" +
		"x-date:" + p.XDate + "\n"
	canonicalRequest := strings.Join([]string{
		p.Method, p.Path, canonicalQuery, canonicalHeaders, volcSignedHeaders, payloadHash,
	}, "\n")

	scope := p.XDate[:8] + "/" + p.Region + "/" + p.Service + "/request"
	stringToSign := strings.Join([]string{
		"HMAC-SHA256", p.XDate, scope, HexSha256(canonicalRequest),
	}, "\n")
	signature := hex.EncodeToString(HMACSHA256(SigningKey(p.SecretKey, p.XDate[:8], p.Region, p.Service), stringToSign))
	return V4SignedOutput{
		XDate:          p.XDate,
		PayloadHash:    payloadHash,
		CanonicalQuery: canonicalQuery,
		Authorization: fmt.Sprintf(
			"HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
			p.AccessKey, scope, volcSignedHeaders, signature),
	}
}

// volcCanonicalQuery V4 canonical query:键字典序,RFC3986 编码(空格 %20,非 + 形态)。
func volcCanonicalQuery(query url.Values) string {
	keys := SortKeys(query)
	encoded := make([]string, 0, len(keys))
	for _, k := range keys {
		encoded = append(encoded, rfc3986Encode(k)+"="+rfc3986Encode(query.Get(k)))
	}
	return strings.Join(encoded, "&")
}

// rfc3986Encode RFC3986 percent-encoding:空格为 %20,不用 QueryEscape 的 + 形态。
func rfc3986Encode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}
