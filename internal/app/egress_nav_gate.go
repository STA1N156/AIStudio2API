package app

import (
	"context"
	"github.com/Mag1cFall/AIStudio2API/internal/egress"
	"strings"
	"sync"
	"time"
)

var lookupEgress = egress.Lookup

const (
	egressNavIPTTL         = 5 * time.Minute
	egressNavLookupTimeout = 3 * time.Second
)

var egressNavIPFailTTL = 30 * time.Second

type egressNavIPCache struct {
	ip      string
	expires time.Time
}

// egressNavGate 串行化预热阶段同一出口公网 IP 的 AI Studio 页面导航，不同出口 IP 互不阻塞
// mu 保护 slots、ips（成功按 egressNavIPTTL、失败按 egressNavIPFailTTL 缓存）与 inflight（合并同代理并发出口 IP 查询）
type egressNavGate struct {
	mu       sync.Mutex
	slots    map[string]chan struct{}
	ips      map[string]egressNavIPCache
	inflight map[string]chan struct{}
}

func (g *egressNavGate) resolveIP(ctx context.Context, proxy string) string {
	key := strings.TrimSpace(proxy)
	for {
		now := time.Now()
		g.mu.Lock()
		if cached, ok := g.ips[key]; ok && now.Before(cached.expires) {
			g.mu.Unlock()
			return cached.ip
		}
		if wait, ok := g.inflight[key]; ok {
			g.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ""
			}
		}
		if g.inflight == nil {
			g.inflight = make(map[string]chan struct{})
		}
		wait := make(chan struct{})
		g.inflight[key] = wait
		g.mu.Unlock()

		lookupCtx, cancel := context.WithTimeout(ctx, egressNavLookupTimeout)
		exit, err := lookupEgress(lookupCtx, key)
		cancel()
		ip := ""
		if err == nil {
			ip = strings.TrimSpace(exit.IP)
		}
		g.mu.Lock()
		if g.ips == nil {
			g.ips = make(map[string]egressNavIPCache)
		}
		if ip != "" {
			g.ips[key] = egressNavIPCache{ip: ip, expires: time.Now().Add(egressNavIPTTL)}
		} else if ctx.Err() == nil {
			g.ips[key] = egressNavIPCache{ip: "", expires: time.Now().Add(egressNavIPFailTTL)}
		}
		delete(g.inflight, key)
		close(wait)
		g.mu.Unlock()
		return ip
	}
}

func (g *egressNavGate) acquire(ctx context.Context, proxy string, resolveIP bool) (func(), error) {
	key := "proxy:" + strings.TrimSpace(proxy)
	if resolveIP {
		if ip := g.resolveIP(ctx, proxy); ip != "" {
			key = "ip:" + ip
		}
	}
	g.mu.Lock()
	if g.slots == nil {
		g.slots = make(map[string]chan struct{})
	}
	slot := g.slots[key]
	if slot == nil {
		slot = make(chan struct{}, 1)
		g.slots[key] = slot
	}
	g.mu.Unlock()
	select {
	case slot <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-slot }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (manager *accountWorkerManager) accountProxy(accountID string) string {
	manager.mu.RLock()
	account := manager.accounts[accountID]
	manager.mu.RUnlock()
	if account == nil {
		return ""
	}
	account.mu.Lock()
	defer account.mu.Unlock()
	return strings.TrimSpace(account.config.Proxy)
}

func (manager *accountWorkerManager) hasMultipleAccountProxies() bool {
	manager.mu.RLock()
	accounts := make([]*accountWorker, 0, len(manager.accounts))
	for _, account := range manager.accounts {
		accounts = append(accounts, account)
	}
	manager.mu.RUnlock()
	first := ""
	hasFirst := false
	for _, account := range accounts {
		account.mu.Lock()
		proxy := strings.TrimSpace(account.config.Proxy)
		account.mu.Unlock()
		if !hasFirst {
			first = proxy
			hasFirst = true
		} else if proxy != first {
			return true
		}
	}
	return false
}
