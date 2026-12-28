package proxy

import (
	"io"
	"net/http"
	"strings"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/failover"
)

// stashMode 非 2xx 错误体的透传暂存档位:换道类错误零暂存;native 不换道类回放只需 CT
// (避免每请求整头克隆);multimodal 原样透传需全头。旧签名 stash/headers 双 bool 的
// (false,true) 组合并不存在,三值枚举即真实档位。
type stashMode int

const (
	stashNone        stashMode = iota // 不暂存,换道类交候选循环统一出口
	stashCT                           // 仅暂存 body/status/CT(native 回放形态)
	stashFullHeaders                  // 暂存 body/status/全头(multimodal 原样回放形态)
)

// absorbNon2xx 上游非 2xx 的单点归类：六条 attempt 路径（nonstream/stream/embeddings/
// images/native/multimodal）曾各复制同一套「分类 → 欠费证据 → 状态落账 → Retry-After →
// 可读 message → Warn 日志」五连，此处收敛；差异仅两点，均由参数表达：
//   - body 由调用方读好传入（multimodal 在读取阶段有限长判别的自有语义，不在此重复读体）；
//   - stash 档位决定透传载体的暂存量,见 stashMode。
func (p *Proxy) absorbNon2xx(r *http.Request, ad adapter.Adapter, m *meterState,
	resp *http.Response, body []byte, stash stashMode) failover.ErrorClass {
	class := ad.Classify(resp.StatusCode, body)

	m.creditEvidence = isCreditExhausted(resp.StatusCode, body)
	m.status, m.class = statusError, class
	if class == failover.ClassRateLimited {
		m.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	}
	switch stash {
	case stashCT:
		m.upstreamBody, m.upstreamStatus = body, resp.StatusCode
		m.upstreamCT = resp.Header.Get("Content-Type")
	case stashFullHeaders:
		m.upstreamBody, m.upstreamStatus = body, resp.StatusCode
		m.upstreamCT = resp.Header.Get("Content-Type")
		m.upstreamHeaders = resp.Header.Clone()
	}
	// 保留上游可读错误信息；最终错误信封由候选循环生成。
	m.upstreamMsg = upstreamMessage(body, "上游供应商返回错误")
	p.logger.Warn("上游非 2xx",
		"request_id", loggingRequestID(r.Context()),
		"status", resp.StatusCode,
		"error_detail", truncateForLog(body),
	)
	return class
}

// readNon2xxBody 就地读取上游错误体，上限 maxUpstreamErrBody；六条路径共用。
func readNon2xxBody(resp *http.Response) []byte {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrBody))
	return b
}

// writeUpstreamResponse 上游响应原样回放单点(直通不换道类错误透传与 multimodal 原样回放共用):
// headers 非 nil 全头透传(剥离逐跳头);nil 时仅置 Content-Type(ct 空值兜底 application/json,
// native 错误体只暂存 CT)。status 零值兜底 502,状态缺失的迟到回放不得写出 200 语义。
// 体字节零改写,直通信封原样到达客户端(信封分域契约)。
func writeUpstreamResponse(w http.ResponseWriter, status int, headers http.Header, ct string, body []byte) {
	if headers != nil {
		copyEndToEndHeaders(w.Header(), headers)
	} else if ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	if status == 0 {
		status = http.StatusBadGateway
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func copyEndToEndHeaders(dst, src http.Header) {
	hopByHop := map[string]bool{
		"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
		"Proxy-Authorization": true, "Proxy-Connection": true, "Te": true,
		"Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
	}
	for _, value := range src.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			hopByHop[http.CanonicalHeaderKey(strings.TrimSpace(token))] = true
		}
	}
	for name, values := range src {
		if hopByHop[http.CanonicalHeaderKey(name)] {
			continue
		}
		for _, value := range values {
			dst.Add(name, value)
		}
	}
}
