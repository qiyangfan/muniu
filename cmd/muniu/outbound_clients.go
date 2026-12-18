package main

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/proxy"
)

var errOutboundClientRegistryClosed = errors.New("出站 client 注册器已关闭")
var errOutboundProxyInactive = errors.New("出站代理 URL 不属于当前拓扑")

type outboundClientRegistry struct {
	mu        sync.Mutex
	dial      time.Duration
	clients   map[string]*http.Client
	active    map[string]struct{}
	pinned    map[string]struct{}
	newClient func(string, time.Duration) (*http.Client, error)
	closed    bool
}

func newOutboundClientRegistry(dial time.Duration) *outboundClientRegistry {
	return &outboundClientRegistry{
		dial:    dial,
		clients: make(map[string]*http.Client),
		active:  make(map[string]struct{}),
		pinned:  make(map[string]struct{}),
		newClient: func(raw string, dial time.Duration) (*http.Client, error) {
			return proxy.ProxiedClient(raw, dial)
		},
	}
}

func (r *outboundClientRegistry) client(raw string) (*http.Client, error) {
	return r.get(raw, false)
}

func (r *outboundClientRegistry) bindBalance(raw string) (*http.Client, error) {
	return r.get(raw, true)
}

func (r *outboundClientRegistry) get(raw string, pin bool) (*http.Client, error) {
	if raw == "" {
		return nil, nil
	}
	if r == nil {
		return nil, errOutboundClientRegistryClosed
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errOutboundClientRegistryClosed
	}
	if !pin {
		if _, ok := r.active[raw]; !ok {
			return nil, errOutboundProxyInactive
		}
	}
	if cl := r.clients[raw]; cl != nil {
		if pin {
			r.pinned[raw] = struct{}{}
		}
		return cl, nil
	}
	cl, err := r.newClient(raw, r.dial)
	if err != nil {
		return nil, err
	}
	r.clients[raw] = cl
	if pin {
		r.pinned[raw] = struct{}{}
	}
	return cl, nil
}

func (r *outboundClientRegistry) syncTopology(providers []config.Provider) {
	if r == nil {
		return
	}
	active := make(map[string]struct{}, len(providers))
	for _, provider := range providers {
		if provider.ProxyURL != "" {
			active[provider.ProxyURL] = struct{}{}
		}
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.active = active
	var removed []*http.Client
	for raw, cl := range r.clients {
		if _, ok := active[raw]; ok {
			continue
		}
		if _, ok := r.pinned[raw]; ok {
			continue
		}
		delete(r.clients, raw)
		removed = append(removed, cl)
	}
	r.mu.Unlock()
	for _, cl := range removed {
		cl.CloseIdleConnections()
	}
}

func (r *outboundClientRegistry) close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	clients := make([]*http.Client, 0, len(r.clients))
	for _, cl := range r.clients {
		clients = append(clients, cl)
	}
	clear(r.clients)
	clear(r.active)
	clear(r.pinned)
	r.mu.Unlock()
	for _, cl := range clients {
		cl.CloseIdleConnections()
	}
}

func (r *outboundClientRegistry) size() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.clients)
}
