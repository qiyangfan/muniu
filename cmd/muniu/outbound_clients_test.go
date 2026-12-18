package main

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/health"
)

type outboundCloseTracker struct {
	closed atomic.Int64
}

func (t *outboundCloseTracker) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected request")
}

func (t *outboundCloseTracker) CloseIdleConnections() {
	t.closed.Add(1)
}

func TestOutboundClientRegistry_连续热替换与启动余额绑定(t *testing.T) {
	registry := newOutboundClientRegistry(time.Second)
	trackers := map[string]*outboundCloseTracker{}
	var trackersMu sync.Mutex
	registry.newClient = func(raw string, _ time.Duration) (*http.Client, error) {
		tracker := &outboundCloseTracker{}
		trackersMu.Lock()
		trackers[raw] = tracker
		trackersMu.Unlock()
		return &http.Client{Transport: tracker}, nil
	}

	balanceClient, err := registry.bindBalance("http://shared-proxy:8080")
	if err != nil {
		t.Fatal(err)
	}
	registry.syncTopology([]config.Provider{{Name: "active", ProxyURL: "http://shared-proxy:8080"}})
	probeClient, err := registry.client("http://shared-proxy:8080")
	if err != nil {
		t.Fatal(err)
	}
	if probeClient != balanceClient {
		t.Fatal("相同代理 URL 的余额与探针必须共用 client")
	}

	registry.syncTopology([]config.Provider{
		{Name: "active", ProxyURL: "http://shared-proxy:8080"},
		{Name: "old", ProxyURL: "http://old-proxy:8080"},
	})
	oldClient, err := registry.client("http://old-proxy:8080")
	if err != nil {
		t.Fatal(err)
	}
	registry.syncTopology([]config.Provider{{Name: "active", ProxyURL: "http://new-proxy:8080"}})
	newClient, err := registry.client("http://new-proxy:8080")
	if err != nil {
		t.Fatal(err)
	}
	if registry.size() != 2 {
		t.Fatalf("缓存应只保留启动余额绑定和当前拓扑 URL,实际 %d", registry.size())
	}
	trackersMu.Lock()
	oldTracker := trackers["http://old-proxy:8080"]
	trackersMu.Unlock()
	if oldTracker == nil || oldTracker.closed.Load() != 1 {
		t.Fatal("旧拓扑 URL 应被删除并回收空闲连接")
	}
	if oldClient == newClient {
		t.Fatal("代理 URL 变化后不得复用旧 client")
	}

	registry.syncTopology([]config.Provider{{Name: "active", ProxyURL: "http://next-proxy:8080"}})
	if registry.size() != 1 {
		t.Fatalf("连续替换后只能保留启动余额绑定 URL,实际 %d", registry.size())
	}
	registry.close()
	if registry.size() != 0 {
		t.Fatalf("关闭后 client 缓存应清空,实际 %d", registry.size())
	}
	if got := trackers["http://shared-proxy:8080"].closed.Load(); got != 1 {
		t.Fatalf("关闭时应回收余额绑定 client 的空闲连接,实际 %d", got)
	}
	if got := trackers["http://new-proxy:8080"].closed.Load(); got != 1 {
		t.Fatalf("拓扑替换应回收旧 client 的空闲连接,实际 %d", got)
	}
}

func TestHealthChannelSnapshot_零声明代理使用默认client(t *testing.T) {
	base := map[string]health.Channel{"provider": {Name: "provider"}}
	snapshot, ok := healthChannelSnapshot(base, config.Provider{Name: "provider"}, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if !ok {
		t.Fatal("已声明渠道应生成探针快照")
	}
	if snapshot.Outbound != nil {
		t.Fatal("未声明渠道代理时必须保留默认 HTTP client")
	}
}

func TestHealthChannelSnapshot_代理尚未同步时跳过探针(t *testing.T) {
	registry := newOutboundClientRegistry(time.Second)
	base := map[string]health.Channel{"provider": {Name: "provider"}}
	snapshot, ok := healthChannelSnapshot(base, config.Provider{
		Name: "provider", ProxyURL: "http://proxy.example:8080",
	}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), registry)
	if ok {
		t.Fatalf("代理尚未同步时不得返回会使用默认直连的探针配置: %+v", snapshot)
	}
}

func TestHealthChannelSnapshot_注册表关闭时跳过探针(t *testing.T) {
	registry := newOutboundClientRegistry(time.Second)
	registry.close()
	base := map[string]health.Channel{"provider": {Name: "provider"}}
	snapshot, ok := healthChannelSnapshot(base, config.Provider{
		Name: "provider", ProxyURL: "http://proxy.example:8080",
	}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), registry)
	if ok {
		t.Fatalf("注册表关闭后不得回退默认直连: %+v", snapshot)
	}
}
