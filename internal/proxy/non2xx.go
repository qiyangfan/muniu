package proxy

import (
	"io"
	"net/http"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/failover"
)

// absorbNon2xx 上游非 2xx 的单点归类：六条 attempt 路径（nonstream/stream/embeddings/
// images/native/multimodal）曾各复制同一套「分类 → 欠费证据 → 状态落账 → Retry-After →
// 可读 message → Warn 日志」五连，此处收敛；差异仅两点，均由参数表达：
//   - body 由调用方读好传入（multimodal 在读取阶段有上限+1 的自有语义，不在此重复读体）；
//   - stash=true 暂存原样透传载体（body/status/CT[/headers]），供不换道类错误原样回放。
//
// headers 仅 multimodal 需要（透传需全头），native 只需 CT；为避免为单一调用点扩表，
// 一并暂存，代价是一次 Header.Clone。
func (p *Proxy) absorbNon2xx(r *http.Request, ad adapter.Adapter, m *meterState,
	resp *http.Response, body []byte, stash bool, headers bool) failover.ErrorClass {
	class := ad.Classify(resp.StatusCode, body)

	m.creditEvidence = isCreditExhausted(resp.StatusCode, body)
	m.status, m.class = "error", class
	if class == failover.ClassRateLimited {
		m.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	}
	if stash {
		m.upstreamBody, m.upstreamStatus = body, resp.StatusCode
		m.upstreamCT = resp.Header.Get("Content-Type")
		if headers {
			m.upstreamHeaders = resp.Header.Clone()
		}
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
