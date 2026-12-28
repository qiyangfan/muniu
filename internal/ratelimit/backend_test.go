// For 后端选择工厂测试：缺省/显式 inmem 为实例自治、redis 缺 addr 与非法 backend
// 的装配错误文案逐字校验（文案是启动配置契约）、redis 构造成功即共享后端就位。
package ratelimit

import "testing"

func TestFor_后端选择(t *testing.T) {
	// 缺省（空串）= inmem：共享后端 nil，记账走进程内 TPM。
	tpm, rec, shared, err := For("", "", nil)
	if err != nil {
		t.Fatalf("缺省 backend 应装配成功: %v", err)
	}
	if tpm == nil || rec == nil || shared != nil {
		t.Fatalf("inmem 形态应 tpm/recorder 就位且 shared=nil, 实得 %v/%v/%v", tpm, rec, shared)
	}

	// 显式 inmem 同形。
	_, _, shared, err = For("inmem", "", nil)
	if err != nil || shared != nil {
		t.Fatalf("显式 inmem 应与缺省同形: err=%v shared=%v", err, shared)
	}

	// redis 缺 addr：错误文案逐字（装配层据此提示配置补齐，不得改写）。
	_, _, _, err = For("redis", "", nil)
	if err == nil || err.Error() != "ratelimit.backend=redis 需要配置 ratelimit.redis_addr" {
		t.Fatalf("redis 缺 addr 文案不符: %v", err)
	}

	// 非法 backend：错误文案逐字。
	_, _, _, err = For("memcached", "", nil)
	if err == nil || err.Error() != "ratelimit.backend 须为 inmem|redis,got memcached" {
		t.Fatalf("非法 backend 文案不符: %v", err)
	}

	// redis 带 addr：构造成功（连通性惰性验证），共享后端就位，记账回填器指向共享视图。
	tpm, rec, shared, err = For("redis", "127.0.0.1:6379", nil)
	if err != nil {
		t.Fatalf("redis 装配应成功(连通性惰性): %v", err)
	}
	if shared == nil || tpm == nil || rec == nil {
		t.Fatalf("redis 形态应三件套就位: %v/%v/%v", tpm, rec, shared)
	}
	if _, ok := rec.(CompositeRecorder); !ok {
		t.Fatalf("记账回填器应为 CompositeRecorder, 实得 %T", rec)
	}
	if err := shared.Close(); err != nil {
		t.Fatalf("共享后端关闭: %v", err)
	}
}
