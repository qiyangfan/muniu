// 入站协议 wrapper 六胞胎的共享骨架：messages/responses/gemini 各自的流式与非流式 writer
// 曾各自复制同一段状态位、分帧泵、直通模式位与冲刷逻辑，随协议增多线性膨胀且易漂移；
// 收敛为可嵌入核心后机械不变式单源，新增入站协议只补协议事件钩子与信封改写。
// 流式协议差异经 sseFrameSink 注入；非流式的成功体改写与错误信封处置留在各协议 flush。
package proxy

import (
	"bytes"
	"net/http"
)

// sseFrameSink 流式骨架的协议差异钩子：内容帧与终态如何合成协议事件由各协议 writer 提供，
// 骨架保证直通位、终态吞帧、半帧拼接与首帧不变式的机械语义。
type sseFrameSink interface {
	initEvent() []byte               // 首帧不变式事件；协议无 Init 概念返回 nil（如 gemini）
	feedEvents(line string) [][]byte // 一帧内容 data 翻译出的协议事件序列
	failedEvent(msg string) []byte   // 流中错误帧的协议事件
	doneEvents() [][]byte            // [DONE] 终态事件序列
	interrupted() []byte             // 流已开始未收尾的断流兜底事件;nil=无合成(gemini)
	rewriteResidual()                // 流未开始时 tail 残留的协议化改写（finish 专用，信封形态各异）
}

// sseStreamCore 三条入站翻译链流式 writer 的共享骨架：直通模式位、半帧残留、终态吞帧与
// 首帧不变式。Write 边界不保证与 SSE 帧对齐，tail 跨写入续拼；协议差异经 sink 注入。
type sseStreamCore struct {
	http.ResponseWriter
	sink     sseFrameSink
	tail     []byte // 半帧残留：SSE 以 \n\n 分隔，Write 边界不保证对齐
	created  bool   // 首帧不变式：Init 已发；无 Init 概念的协议只翻位不产帧
	finished bool
	native   bool // 直通模式位，setNativeMode 仅首字节提交前生效
}

// setNativeMode 直通模式位：首字节提交前唯一切换点，翻译已开闸或已提交绝不切换形态。
func (c *sseStreamCore) setNativeMode(n bool) {
	if c.created || c.finished {
		return
	}
	c.native = n
}

func (c *sseStreamCore) Write(b []byte) (int, error) {
	if c.native {
		// 直通：原字节透传并冲刷，与翻译路径逐事件节奏一致
		n, err := c.ResponseWriter.Write(b)
		if f, ok := c.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
		return n, err
	}
	if c.finished {
		return len(b), nil // 终帧已写出，吞掉后续 [DONE] 等
	}
	c.tail = append(c.tail, b...)
	ok, err := splitSSEFrames(&c.tail, c.feedFrame)
	if !ok {
		return 0, err
	}
	return len(b), nil
}

// feedFrame 处理一帧完整 SSE data：空帧跳过，[DONE] 转终态，流中错误帧诚实失败
// （不伪造正常终帧），内容帧翻译为协议事件。
func (c *sseStreamCore) feedFrame(line string) error {
	if line == "" {
		return nil
	}
	if line == "[DONE]" {
		c.complete()
		return nil
	}
	if msg, _, ok := probeSSEError(line); ok {
		c.ensureCreated() // 防御对称：错误帧先于任何内容帧时仍保证首帧
		c.emit(appendSSE(c.sink.failedEvent(msg)))
		c.finished = true
		return nil
	}
	c.ensureCreated()
	for _, ev := range c.sink.feedEvents(line) {
		c.emit(appendSSE(ev))
	}
	return nil
}

// ensureCreated 首帧不变式：任意内容或错误帧前必须已发 Init；无 Init 概念的协议只翻位不产帧。
func (c *sseStreamCore) ensureCreated() {
	if c.created {
		return
	}
	if ev := c.sink.initEvent(); len(ev) > 0 {
		c.emit(appendSSE(ev))
	}
	c.created = true
}

// complete 终态：先保证首帧不变式再合成协议终态事件；重复调用被吞掉，
// 终态后的写入由 Write 吞帧。
func (c *sseStreamCore) complete() {
	if c.finished {
		return
	}
	c.ensureCreated()
	for _, ev := range c.sink.doneEvents() {
		c.emit(appendSSE(ev))
	}
	c.finished = true
}

// finish 委托返回后兜底：直通模式零兜底（上游形态已原样转发，不合成任何帧）。
// 管道在流开始前失败时 writeError 写单行 JSON 信封、无 \n\n 分隔，tail 残留即信封，
// 交 rewriteResidual 按协议形态改写；流已开始未收尾按断流合成协议失败事件，
// 合成差异经 sink.interrupted 注入(gemini 无 finish 期合成机制,返回 nil 即零兜底)。
func (c *sseStreamCore) finish() {
	if c.finished || c.native {
		return
	}
	if !c.created {
		c.sink.rewriteResidual()
		return
	}
	if ev := c.sink.interrupted(); len(ev) > 0 {
		c.emit(appendSSE(ev))
		c.finished = true
	}
}

func (c *sseStreamCore) emit(frame []byte) {
	_, _ = c.ResponseWriter.Write(frame) //nolint:gosec // 帧由适配器按协议编码后透传
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Flush 穿透 http.Flusher 探测，trackWriter 与逐事件冲刷契约依赖此方法。
func (c *sseStreamCore) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// bufferedNonStreamCore 入站非流式 writer 的共享骨架：状态码记忆、提交位与直通模式位，
// 翻译路径 200 成功体缓冲、委托返回后经 rewriteSuccess 钩子改写写出。错误信封处置按协议分流：
// messages/responses 的信封原样直写（bufferErrors=false），gemini 须缓冲后在 flush 统一
// 改写为 Gemini 信封形态（bufferErrors=true）。
type bufferedNonStreamCore struct {
	http.ResponseWriter
	status       int
	body         bytes.Buffer
	flushed      bool
	native       bool // 直通模式位，setNativeMode 仅首字节提交前生效
	bufferErrors bool // 错误信封是否随成功体一同缓冲改写，仅 gemini 置位
	// rewriteSuccess 翻译路径 200 成功体的协议改写钩子(构造时注入);失败或 nil 即原样透传。
	rewriteSuccess func(body []byte) []byte
}

// setNativeMode 直通模式位：首字节提交前唯一切换点，已提交绝不切换。
func (w *bufferedNonStreamCore) setNativeMode(n bool) {
	if w.flushed {
		return
	}
	w.native = n
}

func (w *bufferedNonStreamCore) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
	w.flushed = true
}

func (w *bufferedNonStreamCore) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
		w.ResponseWriter.WriteHeader(http.StatusOK)
	}
	if w.native || (w.status != http.StatusOK && !w.bufferErrors) {
		return w.ResponseWriter.Write(b) // 直通恒等写或错误信封直写，不缓冲
	}
	return w.body.Write(b)
}

// Flush 穿透，非流式场景无人调用，保持接口完整。
func (w *bufferedNonStreamCore) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// writeSuccessTranslated 翻译路径 200 成功体的通用 flush:守卫(直通已恒等直写、错误信封
// 按协议处置)与写出单源,协议差异仅在 rewriteSuccess 钩子。
func (w *bufferedNonStreamCore) writeSuccessTranslated() {
	if w.native || w.status != http.StatusOK {
		return
	}
	out := w.body.Bytes()
	if w.rewriteSuccess != nil {
		out = w.rewriteSuccess(out)
	}
	_, _ = w.ResponseWriter.Write(out)
}
