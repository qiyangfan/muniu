// embeddings 响应 DTO 测试:进程内嵌入通道的消费形态,marshal/roundtrip 钉死字段形态。
package protocol

import (
	"encoding/json"
	"testing"
)

func TestEmbeddingsResponse_roundtrip(t *testing.T) {
	body := []byte(`{"data":[{"embedding":[1.5,-2.25,0]}]}`)
	var resp EmbeddingsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != 1 || len(resp.Data[0].Embedding) != 3 || resp.Data[0].Embedding[1] != -2.25 {
		t.Fatalf("响应解析不符: %+v", resp)
	}
	out, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var again EmbeddingsResponse
	if err := json.Unmarshal(out, &again); err != nil {
		t.Fatal(err)
	}
	if len(again.Data) != 1 || len(again.Data[0].Embedding) != 3 || again.Data[0].Embedding[0] != 1.5 {
		t.Fatalf("marshal/roundtrip 失真: %s", out)
	}
	// 空向量与空数据不 panic,消费方(embedder)自行判空
	empty, err := json.Marshal(EmbeddingsResponse{})
	if err != nil {
		t.Fatal(err)
	}
	if string(empty) != `{"data":null}` {
		t.Fatalf("零值序列化形态不符: %s", empty)
	}
}
