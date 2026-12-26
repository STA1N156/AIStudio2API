package aistudio

import "time"

// WarmModelPlan 按本轮的运行中和启动中账户计算缺口，不保存名单或轮询位置。
// 已在接单的环境也计入保底；补充时只挑当前空闲的账户。
func (p *AccountPool) WarmModelPlan(modelID string, resident []string, target, limit int) (map[string]bool, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := AccountSelection{ModelID: modelID, Method: "generateContent", Channel: ChannelPlayground}
	if !p.channelEnabledLocked(s.Channel) {
		return nil, nil
	}
	if channel, bound := p.modelChannels[modelID]; bound && channel != s.Channel {
		return nil, nil
	}
	var allowed map[string]bool
	if ids, bound := p.modelAccounts[modelID]; bound {
		allowed = make(map[string]bool, len(ids))
		for _, id := range ids {
			allowed[id] = true
		}
	}
	now := time.Now()
	usable := func(a *Account) bool {
		if a == nil || !a.Config.Enabled || a.State != AccountReady || a.transition != "" ||
			allowed != nil && !allowed[a.ID] || !p.channelSupportsLocked(a, s.Channel, s) {
			return false
		}
		_, cooling := selectionCooldown(a, modelID, s, now)
		return !cooling
	}
	ready := make(map[string]bool, len(resident))
	for _, id := range resident {
		if usable(p.byID[id]) {
			ready[id] = true
		}
	}
	need := min(limit, target-len(ready))
	if need <= 0 {
		return ready, nil
	}
	order, _ := p.selectionIndicesLocked(AccountSelection{})
	var next []string
	for index := range p.rotatedIndicesLocked(order, modelID) {
		a := p.accounts[index]
		if ready[a.ID] || a.active != 0 || a.exclusive || a.exclusiveWaiters > 0 || a.authRefreshers > 0 || !usable(a) {
			continue
		}
		next = append(next, a.ID)
		if len(next) == need {
			break
		}
	}
	return ready, next
}
