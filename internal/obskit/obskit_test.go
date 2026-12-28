// obskit 单元测试:纯函数逐个钉行为,FetchJSON 用 httptest 覆盖分类与纪律。
package obskit

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHMACSHA256与HexSha256(t *testing.T) {
	// 固定向量:SHA-256("abc") 已知摘要
	if got := HexSha256("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("HexSha256 摘要漂移: %s", got)
	}
	// RFC 4231 TC#1 独立固定向量:HMAC-SHA256(key=0x0b×20, data="Hi There")。
	// 签名原语不得以实现自身当预言(项目曾有签名链测试同源自洽、真机
	// SignatureDoesNotMatch 事故),必须对公开测试向量逐字节对拍。
	const want = "b0344c61d8db38535ca8afceaf0bf12b881dc200c9833da726e9376c2e32cff7"
	if got := hex.EncodeToString(HMACSHA256([]byte(strings.Repeat("\x0b", 20)), "Hi There")); got != want {
		t.Fatalf("HMACSHA256 摘要漂移: %s", got)
	}
}

// TestSigningKey 派生链逐级 HMAC,与手算四步对拍。
func TestSigningKey(t *testing.T) {
	got := SigningKey("s", "20260101", "cn", "svc")
	want := HMACSHA256(HMACSHA256(HMACSHA256([]byte("s"), "20260101"), "cn"), "svc")
	if string(got) == string(want) {
		t.Fatal("派生链缺少终止符 request,应与三级链不同")
	}
	wantReq := HMACSHA256(want, "request")
	if string(got) != string(wantReq) {
		t.Fatal("派生链漂移: 日期→region→service→request")
	}
}

func TestHostOf(t *testing.T) {
	cases := map[string]string{
		"https://obs.example.com":      "obs.example.com",
		"https://obs.example.com/path": "obs.example.com",
		"http://127.0.0.1:9000":        "127.0.0.1:9000",
		"https://h.cn/x/y?z=1":         "h.cn",
		"obs.example.com":              "obs.example.com", // 无 scheme 原样返回
	}
	for in, want := range cases {
		if got := HostOf(in); got != want {
			t.Errorf("HostOf(%q)=%q want %q", in, got, want)
		}
	}
}

func TestOrigin(t *testing.T) {
	cases := map[string]string{
		"https://obs.example.com/v1/metrics": "https://obs.example.com",
		"https://obs.example.com":            "https://obs.example.com",
		"http://127.0.0.1:9000/x":            "http://127.0.0.1:9000",
		"not-a-url":                          "not-a-url",
	}
	for in, want := range cases {
		if got := Origin(in); got != want {
			t.Errorf("Origin(%q)=%q want %q", in, got, want)
		}
	}
}

func TestSortKeys与SortStringKeys(t *testing.T) {
	v := url.Values{"b": {"2"}, "a": {"1"}, "c": {"3"}}
	keys := SortKeys(v)
	if keys[0] != "a" || keys[1] != "b" || keys[2] != "c" {
		t.Fatalf("SortKeys 字典序漂移: %v", keys)
	}
	m := map[string]string{"z": "1", "a": "2"}
	sk := SortStringKeys(m)
	if sk[0] != "a" || sk[1] != "z" {
		t.Fatalf("SortStringKeys 字典序漂移: %v", sk)
	}
}

func TestRFC3339(t *testing.T) {
	ts := time.Date(2026, 12, 25, 8, 30, 15, 500_000_000, time.FixedZone("CST", 8*3600))
	if got, want := RFC3339(ts), "2026-12-25T00:30:15Z"; got != want {
		t.Fatalf("RFC3339=%s want %s(须 UTC 且截断亚秒)", got, want)
	}
}

func TestDefault兜底(t *testing.T) {
	if DefaultDur(0, time.Second) != time.Second || DefaultDur(time.Millisecond, time.Second) != time.Millisecond {
		t.Fatal("DefaultDur 非正取缺省语义漂移")
	}
	if DefaultInt(0, 3) != 3 || DefaultInt(5, 3) != 5 {
		t.Fatal("DefaultInt 语义漂移")
	}
	if DefaultInt64(-1, 7) != 7 || DefaultInt64(9, 7) != 9 {
		t.Fatal("DefaultInt64 负值取缺省语义漂移")
	}
}

// TestFetchJSON_分类与纪律 出站件:鉴权/状态码/UseNumber/limit 信封逐支覆盖。
func TestFetchJSON_分类与纪律(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte(`{"amount":123}`))
		case "/raw":
			if r.Header.Get("Authorization") != "authvalue" {
				http.Error(w, "bad auth", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/bearer":
			if r.Header.Get("Authorization") != "Bearer sk" {
				http.Error(w, "bad auth", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/cred":
			w.WriteHeader(http.StatusForbidden)
		case "/http":
			w.WriteHeader(http.StatusBadGateway)
		case "/badjson":
			_, _ = w.Write([]byte(`{`))
		}
	}))
	defer srv.Close()

	var out map[string]any
	ctx := context.Background()
	if err := FetchJSON(ctx, srv.Client(), srv.URL+"/ok", "", "bearer", "t", &out); err != nil {
		t.Fatalf("ok: %v", err)
	}
	// UseNumber 纪律:数值必须是 json.Number 而非 float64
	if _, ok := out["amount"].(json.Number); !ok {
		t.Fatalf("UseNumber 纪律失守: %T", out["amount"])
	}
	if err := FetchJSON(ctx, nil, srv.URL+"/raw", "authvalue", "rawAuth", "t", &out); err != nil {
		t.Fatalf("rawAuth: %v", err)
	}
	if err := FetchJSON(ctx, nil, srv.URL+"/bearer", "sk", "bearer", "t", &out); err != nil {
		t.Fatalf("bearer: %v", err)
	}
	for _, tc := range []struct{ path, class string }{
		{"/cred", ClassCredential},
		{"/http", ClassHTTP},
		{"/badjson", ClassParse},
	} {
		err := FetchJSON(ctx, nil, srv.URL+tc.path, "", "bearer", "t", &out)
		var oe *Error
		if !errors.As(err, &oe) || oe.Class != tc.class {
			t.Fatalf("%s 应归类 %s, got %v", tc.path, tc.class, err)
		}
	}
	// 网络失败归类:不可达端口
	err := FetchJSON(context.Background(), srv.Client(), "http://127.0.0.1:1/x", "", "bearer", "t", &out)
	var oe *Error
	if !errors.As(err, &oe) || oe.Class != ClassNetwork {
		t.Fatalf("网络失败应归类 network, got %v", err)
	}
	// 构造失败归类:非法 URL
	if err := FetchJSON(ctx, nil, "http://192.0.2.1:99999\\x", "", "bearer", "t", &out); !errors.As(err, &oe) || oe.Class != ClassParse {
		t.Fatalf("非法 URL 应归类 parse, got %v", err)
	}
}

// TestFetchJSON_超时归类 ctx 截止必须归 timeout 而非 network(告警/重试语义不同类),
// 且错误链经 Unwrap 可被 errors.Is 穿透。
func TestFetchJSON_超时归类(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var out map[string]any
	err := FetchJSON(ctx, srv.Client(), srv.URL+"/slow", "k", "bearer", "t", &out)
	var oe *Error
	if !errors.As(err, &oe) || oe.Class != ClassTimeout {
		t.Fatalf("超时应归类 timeout, got %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("超时错误链应穿透 context.DeadlineExceeded: %v", err)
	}
}

func TestParseFloat64(t *testing.T) {
	if v, ok := ParseFloat64(" 1.5 "); !ok || v != 1.5 {
		t.Fatalf("合法数值应通过: %v %v", v, ok)
	}
	for _, bad := range []string{"", "abc", "NaN", "Inf", "+Inf", "-Inf"} {
		if _, ok := ParseFloat64(bad); ok {
			t.Errorf("%q 应拒绝", bad)
		}
	}
}
