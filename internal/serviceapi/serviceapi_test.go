// 服务只读 API：身份校验、投影输出、错误语义与旧路径退役。
package serviceapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/solvela/muniu/internal/control"
)

const readToken = "read-token-0123456789abcdef"

type fakeVerifier struct {
	client string
	err    error
}

func (f fakeVerifier) Verify(context.Context, string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return f.client, nil
}

func newHandler(projection func(context.Context) (map[string]any, error)) http.Handler {
	return New(Deps{Token: readToken, Projection: projection, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

func serviceReq() *http.Request {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/service/v1/read-projection", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	return req
}

func TestServiceAPI_认证与投影(t *testing.T) {
	h := newHandler(func(context.Context) (map[string]any, error) {
		return map[string]any{"source": "muniu", "service_id": "muniu", "domain": map[string]any{"api_keys": 1}}, nil
	})
	// 匿名 401
	req := serviceReq()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名应 401: %d", rec.Code)
	}
	// 正确 token 200 + 投影信封
	req = serviceReq()
	req.Header.Set("Authorization", "Bearer "+readToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("正确身份应 200: %d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["service_id"] != "muniu" || body["sections"] == nil {
		t.Fatalf("投影不符: %v", body)
	}
}

func TestServiceAPI_本地令牌仅限回环(t *testing.T) {
	h := newHandler(func(context.Context) (map[string]any, error) {
		return map[string]any{"source": "muniu"}, nil
	})
	req := serviceReq()
	req.RemoteAddr = "192.0.2.10:54321"
	req.Header.Set("Authorization", "Bearer "+readToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("非回环来源不得使用本地令牌: %d", rec.Code)
	}
}

func TestServiceAPI_Keycloak服务令牌(t *testing.T) {
	projection := func(context.Context) (map[string]any, error) {
		return map[string]any{"source": "muniu"}, nil
	}
	h := New(Deps{
		Verifier:   fakeVerifier{client: "jinguan-read-muniu"},
		Projection: projection,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	req := serviceReq()
	req.RemoteAddr = "192.0.2.10:54321"
	req.Header.Set("Authorization", "Bearer kc-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Keycloak 服务令牌应 200: %d %s", rec.Code, rec.Body.String())
	}

	bad := New(Deps{
		Verifier:   fakeVerifier{err: errors.New("bad token")},
		Projection: projection,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	rec = httptest.NewRecorder()
	bad.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("校验失败应 401: %d", rec.Code)
	}
}

func TestServiceAPI_旧摘要路径退役(t *testing.T) {
	h := newHandler(func(context.Context) (map[string]any, error) {
		return map[string]any{"source": "muniu"}, nil
	})
	anonymous := httptest.NewRequestWithContext(
		context.Background(), http.MethodGet, "/service/v1/summary", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, anonymous)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("旧路径匿名仍须认证: %d", rec.Code)
	}

	authenticated := serviceReq()
	authenticated.URL.Path = "/service/v1/summary"
	authenticated.Header.Set("Authorization", "Bearer "+readToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, authenticated)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("旧摘要路径应 404: %d %s", rec.Code, rec.Body.String())
	}
}

func TestServiceAPI_投影错误与未装配(t *testing.T) {
	h := newHandler(func(context.Context) (map[string]any, error) {
		return nil, errors.New("db down")
	})
	req := serviceReq()
	req.Header.Set("Authorization", "Bearer "+readToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("投影失败应 500: %d", rec.Code)
	}
	// Projection 未装配 → 404（不返回空壳）
	h2 := newHandler(nil)
	req = serviceReq()
	req.Header.Set("Authorization", "Bearer "+readToken)
	rec = httptest.NewRecorder()
	h2.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未装配投影应 404: %d", rec.Code)
	}
}

// TestServiceIDMatchesControl 双源同值断言：serviceapi 与 control 各自持一份 "muniu"
// （serviceapi 不 import control），改名必须同步，漂移即投影 source 与控制面注册身份分叉。
func TestServiceIDMatchesControl(t *testing.T) {
	if ServiceID != control.ServiceID {
		t.Fatalf("serviceapi.ServiceID(%q) 与 control.ServiceID(%q) 漂移，两处必须同步改名", ServiceID, control.ServiceID)
	}
}
