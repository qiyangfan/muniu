// 单候选 attempt 的跨路径共性:七条路径复制的出站前导六步(issueUpstream)与
// 翻译/直通两条流式路径逐行同构的读帧泵(runStreamPump)单源。
package proxy

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/failover"
)

// issuedUpstream 出站前导结论:resp 为 nil 时 handled/class 有效(出站阶段已终结)。
type issuedUpstream struct {
	resp     *http.Response
	opCtx    context.Context    // attempt 级出站 ctx:断连传导与读帧 goroutine 生命周期
	fired    *atomic.Bool       // first_token 触发位;读体阶段的取消判读(images)仍需消费
	firstTok *time.Timer        // first_token 定时器本体,firstTokGate.open 依赖其句柄
	opCancel context.CancelFunc // opCtx 即时取消;客户端断连/帧间超时的传导入口
	cancel   func()             // 联合回收(firstTok.Stop+opCancel);调用方以 defer 注册
	handled  bool
	class    failover.ErrorClass
}

// issueUpstream 七条 attempt 路径(stream/nonstream/native 流/直通非流/images/embeddings/
// multimodal)各自复制的出站前导六步单点:opCtx/opCancel、first_token 定时器、出站请求构造、
// decorate 钩子(multimodal 的 Accept-Encoding)、上游调用与传输错误归类(classifyTransportErr)。
// 回收语义与旧内联 defer 链一致:调用方先 `defer iss.cancel()` 再 `defer Body.Close()`,
// 出口序为关体→停表→取消。startFailure 注入出站构造失败的处置差异(images 归类不写信封,
// 其余写 500 信封);handled=true 时 resp 为 nil,调用方直接透传 handled/class。
func (p *Proxy) issueUpstream(w http.ResponseWriter, r *http.Request, client *http.Client,
	out *adapter.Outbound, m *meterState, decorate func(*http.Request),
	startFailure func() (bool, failover.ErrorClass)) issuedUpstream {
	opCtx, opCancel := context.WithCancel(r.Context())
	// 触发标志用原子位:Timer.Stop 不幂等,二次调用恒 false,不能作为是否超时的判据
	var firstTokFired atomic.Bool
	firstTok := time.AfterFunc(p.firstTokenTimeout(m), func() {
		firstTokFired.Store(true)
		opCancel()
	})
	iss := issuedUpstream{
		opCtx:    opCtx,
		fired:    &firstTokFired,
		firstTok: firstTok,
		opCancel: opCancel,
		cancel: func() {
			firstTok.Stop()
			opCancel()
		},
	}
	upReq, err := p.outboundRequest(r, opCtx, out)
	if err != nil {
		iss.handled, iss.class = startFailure()
		iss.cancel()
		return iss
	}
	if decorate != nil {
		decorate(upReq)
	}
	//nolint:gosec // 本网关即上游代理:目标 URL 由适配器按渠道 base_url 构造,注入面由 config 校验承担
	resp, err := client.Do(upReq) //nolint:bodyclose // body 由调用方经 issuedUpstream 统一 defer 关闭
	if err != nil {
		iss.handled, iss.class = p.classifyTransportErr(w, r, err, &firstTokFired, m)
		iss.cancel()
		return iss
	}
	iss.resp = resp
	return iss
}

// runStreamPump 翻译/直通两条流式路径逐行同构的读帧泵:客户端断连、帧间超时与读帧三分支。
// native 的 idle-abort 不写断言帧(错误信封按路径分域契约),经 idleExit 注入差异;
// 帧间残余定时器在出口统一回收(stopIdle):翻译路径的既有不变式,直通路径由此补齐——
// 首 token 开闸后提前退出不留计时到 ChunkIdle 的残余定时器。
func (p *Proxy) runStreamPump(r *http.Request, opCancel context.CancelFunc, m *meterState,
	g *firstTokGate, evCh <-chan eventResult,
	step func(res eventResult, ok bool) (done, handled bool, class failover.ErrorClass),
	idleExit func() (bool, failover.ErrorClass)) (bool, failover.ErrorClass) {
	defer g.stopIdle()
	for {
		select {
		case <-r.Context().Done():
			return p.streamClientGone(opCancel, m, g)
		case <-g.idleC:
			return idleExit()
		case res, ok := <-evCh:
			done, handled, class := step(res, ok)
			if done {
				return handled, class
			}
		}
	}
}

// streamIdleAbortState 帧间超时的状态转移(翻译/直通两域共用):上游僵死即已过首 token,
// 已转发部分按估算计量。
func streamIdleAbortState(opCancel context.CancelFunc, m *meterState) {
	opCancel()
	m.status, m.class = statusError, failover.ClassMidStreamFail
	m.est = true
}

// readErrDetail nil-safe 读取错误明细:截断路径 err 为 nil,日志不写 <nil>。
func readErrDetail(err error) string {
	if err == nil {
		return "响应体超限截断"
	}
	return err.Error()
}

// readBodyCapped 上游响应体限长读取单点:limit+1 判别「恰达上限」与「被截断」,
// 恰达 limit 属完整体,超出才判截断。err 为传输读失败(可能带部分体,调用方按取消/中断归类);
// truncated 为超限截断(err 恒 nil)。翻译路径此前无 +1,恰达上限与截断不可分辨,
// native 直通会静默回截断 2xx JSON——本判别修复该缺陷。
func readBodyCapped(r io.Reader, limit int64) (body []byte, err error, truncated bool) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return b, err, false
	}
	return b, nil, int64(len(b)) > limit
}
