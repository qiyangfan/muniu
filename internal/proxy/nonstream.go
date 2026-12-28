// 非流式转发：出站调用、状态透传，2xx 整包回写，非 2xx 归一为错误信封，走状态映射表。
// 三层超时中的 dial(Transport)与 first_token 经 AfterFunc 取消在此生效；非流式没有已过首 token 态。
package proxy

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/failover"
	"github.com/solvela/muniu/internal/protocol"
)

// maxUpstreamErrBody 上游错误 body 读取上限 1MB，仅用于归一化与日志。
const maxUpstreamErrBody = 1 << 20

// maxNonStreamBody 非流式响应缓冲上限 64MB，usage 抽取需全量缓冲。
const maxNonStreamBody = 64 << 20

// attemptNonStream 单候选非流式执行。返回 false 表示失败且未向客户端输出任何字节，可换道。
func (p *Proxy) attemptNonStream(w http.ResponseWriter, r *http.Request, upstream *http.Client,
	ad adapter.Adapter, out *adapter.Outbound, m *meterState) (bool, failover.ErrorClass) {
	m.stream, m.normalize = false, ad.NormalizeUsage
	iss := p.issueUpstream(w, r, upstream, out, m, nil, func() (bool, failover.ErrorClass) {
		p.writeError(w, r, protocol.TypeInternal, "internal", "出站请求构造失败")
		return true, failover.ClassUnknown
	})
	// resp 为 nil 即出站阶段已终结:handled=true(已写信封/断连静默)或 false(dial 失败/首 token
	// 超时,候选循环换道),原样上抛,与旧内联早退逐点一致。
	if iss.resp == nil {
		return iss.handled, iss.class
	}
	defer iss.cancel()
	defer func() { _ = iss.resp.Body.Close() }()
	p.captureQuotaHeaders(m, iss.resp)

	if iss.resp.StatusCode != http.StatusOK {
		class := p.absorbNon2xx(r, ad, m, iss.resp, readNon2xxBody(iss.resp), stashNone)
		return true, class
	}

	// 2xx：全量缓冲，经适配器基座透传或桥接翻译改写，并抽取 usage 计量
	respBody, usageRaw, rerr := readAndRewrite(ad, iss.resp)
	if rerr != nil {
		// 上游响应中断、超限截断或桥接翻译失败：未向客户端写过任何字节，不写头直接归类，
		// 交候选循环决定换道或耗尽出信封；写 502 头再换道会产出 502 头加成功体的矛盾响应
		m.status, m.class = statusError, failover.ClassMidStreamFail
		p.logger.Warn("非流式响应读取/改写失败", "request_id", loggingRequestID(r.Context()), "error_detail", rerr.Error())
		return true, failover.ClassMidStreamFail
	}
	if ct := iss.resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBody)

	m.absorbUsage(usageRaw) // usage 缺失转本地估算，计价需输入文本见 record
	m.outBody = respBody
	return true, ""
}

// classifyTransportErr 区分客户端断连、首 token 超时和拨号失败。
func (p *Proxy) classifyTransportErr(w http.ResponseWriter, r *http.Request, err error,
	firstTokFired *atomic.Bool, m *meterState) (bool, failover.ErrorClass) {
	if r.Context().Err() != nil {
		// 客户端断连：静默退出，不换道不计失败，判定表口径 context_canceled
		m.status = statusClientCancel
		return true, failover.ClassContextCanceled
	}
	m.status = statusError
	if firstTokFired != nil && firstTokFired.Load() {
		// 首 token 超时，计时器触发取消即为此因
		p.logger.Warn("上游首 token 超时", "request_id", loggingRequestID(r.Context()), "error_detail", err.Error())
		m.class = failover.ClassTimeoutFirst
		return false, failover.ClassTimeoutFirst
	}
	var ne net.Error
	m.class = failover.ClassDialFail
	if errors.As(err, &ne) && ne.Timeout() {
		p.logger.Warn("上游拨号超时", "request_id", loggingRequestID(r.Context()), "error_detail", err.Error())
	} else {
		p.logger.Warn("上游连接失败", "request_id", loggingRequestID(r.Context()), "error_detail", err.Error())
	}
	return false, failover.ClassDialFail
}

// parseRetryAfter 解析 Retry-After:delta-seconds 或 HTTP-date;非法/缺失/过去时刻返回 0
// (由调用方回落指数阶梯,不得当成 0 秒冷却立即重试)。
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// truncateForLog 日志用 body 截断，防止大错误体刷爆日志。
func truncateForLog(b []byte) string {
	const limit = 2048
	if len(b) > limit {
		return string(b[:limit]) + "…(截断)"
	}
	return string(b)
}
