// M6 流式编码器共享骨架:Responses 与 Messages 两入站编码器的 Feed 主循环(解析→done 后
// 迟到 usage 吸收→首帧确保→choice-0 过滤→逐 choice 钩子→usage 捕获)与 choice-0 谓词
// 曾两写同款控制流,状态基座收拢于此;事件词汇与 item 生命周期差异以钩子注入留各编码器。
// Gemini 编码器不入 Feed 骨架——工具收束帧全量发射、无 item 生命周期,Feed 结构不同构
// (见 gemini.go GeminiStreamEncoder 注释),仅共享 choice-0 谓词与 usage 捕获。
package protocol

// streamEncoderBase 流式编码器共享状态基座:usage 终值与 done 标记。
type streamEncoderBase struct {
	usage *Usage
	done  bool
}

// captureUsage usage 恒捕获,兼容 finish 帧与独立 usage 帧;done 后到达的迟到 usage 帧
// 同样吸收,Complete 时取终值(responses/messages 各曾两写同款 if 块)。
func (b *streamEncoderBase) captureUsage(c *StreamChunk) {
	if c.Usage != nil {
		b.usage = c.Usage
	}
}

// isLeadChoice choice-0 过滤单谓词:三编码器曾三写 `ch.Index != nil && *ch.Index != 0`
// 内联判断;Index 缺省视为首 choice(部分上游不回填 index)。
func isLeadChoice(ch *StreamChoice) bool {
	return ch.Index == nil || *ch.Index == 0
}

// feedChunk Feed 主循环骨架:解析失败静默吞帧(上游协议异常由调用方归类)、done 后仅吸收
// 迟到 usage、ensureFirst 补发首帧、choice-0 过滤后逐 choice 交钩子、usage 捕获收尾。
// ensureFirst/feedChoice 的事件差异由 responses/messages 两编码器闭包注入,骨架不持词汇。
func feedChunk(
	b *streamEncoderBase, chunk []byte,
	ensureFirst func(out *[][]byte),
	feedChoice func(out *[][]byte, ch *StreamChoice),
) [][]byte {
	c, err := ParseStreamChunk(chunk)
	if err != nil {
		return nil
	}
	if b.done {
		b.captureUsage(c)
		return nil
	}
	var out [][]byte
	ensureFirst(&out)
	for i := range c.Choices {
		ch := &c.Choices[i]
		if !isLeadChoice(ch) {
			continue // 仅映射首 choice,多 choice 映射未定义,防御合流错乱
		}
		feedChoice(&out, ch)
	}
	b.captureUsage(c)
	return out
}
