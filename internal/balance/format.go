package balance

import (
	"fmt"
)

// HumanRemaining 剩余小时的人类表述:"3 天 4 小时"/"5 小时"。估算口径为网关视角,
// 调用方文案应带「约」。credit 的展示串统一走 metering.FormatPrice 单源。
func HumanRemaining(hours int64) string {
	switch {
	case hours < 0:
		return "已透支"
	case hours < 24:
		return fmt.Sprintf("%d 小时", hours)
	default:
		days := hours / 24
		rem := hours % 24
		// 一周以上小时数无信息量,天数为主;一周内保留小时提高紧迫感读感
		if days >= 7 || rem == 0 {
			return fmt.Sprintf("%d 天", days)
		}
		return fmt.Sprintf("%d 天 %d 小时", days, rem)
	}
}
