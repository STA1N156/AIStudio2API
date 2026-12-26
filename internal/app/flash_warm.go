package app

import (
	"context"
	"time"
)

const flash38Model = "gemini-3.8-flash"

type flash38WarmKey struct{}

func (manager *accountWorkerManager) flash38Target() int {
	return min(int(manager.flash38Min.Load()), manager.activeLimit())
}

// 跟随生成服务的生命周期。没有缺口时只检查已就绪的环境。
func (manager *accountWorkerManager) maintainFlash38(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		manager.fillFlash38(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (manager *accountWorkerManager) fillFlash38(ctx context.Context) {
	target := manager.flash38Target()
	if target <= 0 {
		return
	}
	slots := manager.startup.available()
	if slots <= 0 {
		return
	}
	manager.rebalanceMu.Lock()
	resident := manager.ReadyWarmAccountIDs()
	for id := range manager.openings {
		resident = append(resident, id)
	}
	room := manager.activeLimit() - len(resident)
	manager.rebalanceMu.Unlock()

	_, ids := manager.pool.WarmModelPlan(flash38Model, resident, target, slots)
	ids, _ = manager.runtimeAvailable(ids)
	if len(ids) == 0 || ctx.Err() != nil {
		return
	}
	if room <= 0 {
		// 峰值已满时只替换符合原有空闲时限的非保底环境。
		if !manager.makeFlash38Room(ctx) {
			return
		}
		room = 1
	}
	ctx = context.WithValue(ctx, flash38WarmKey{}, true)
	for _, id := range ids[:min(room, len(ids))] {
		manager.expandWorker(ctx, id, flash38Model)
	}
}

func (manager *accountWorkerManager) canStartFlash38(ctx context.Context, id string) bool {
	if ctx.Err() != nil || manager.flash38Target() <= 0 {
		return false
	}
	eligible, _ := manager.pool.WarmModelPlan(flash38Model, []string{id}, 0, 0)
	return eligible[id]
}

func (manager *accountWorkerManager) makeFlash38Room(ctx context.Context) bool {
	manager.rebalanceMu.Lock()
	if len(manager.openings) != 0 || len(manager.WarmAccountIDs()) < manager.activeLimit() {
		manager.rebalanceMu.Unlock()
		return false
	}
	victim := manager.idleWarmVictimBefore("", flash38Model, false, time.Now().Add(-workerIdleTimeout))
	if victim == "" {
		manager.rebalanceMu.Unlock()
		return false
	}
	manager.reserveVictim(victim)
	manager.rebalanceMu.Unlock()
	defer manager.releaseVictim(victim)
	evicted, err := manager.evictIdleWorker(ctx, victim)
	return evicted && err == nil
}
