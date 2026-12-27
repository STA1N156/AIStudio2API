package aistudio

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/waa"
)

// finishVMRequest renews only the failing instance, retaining any active responses.
func (runtime *goWAARuntime) finishVMRequest(vm *waa.Runtime, status int, raw []byte) {
	if vm == nil {
		return
	}
	denied := false
	if status == http.StatusForbidden {
		rpc := DecodeRPCError("GenerateContent", status, raw)
		denied = (rpc.Code == 0 || rpc.Code == 7) &&
			strings.TrimSuffix(strings.TrimSpace(rpc.Message), ".") == "The caller does not have permission"
	}
	runtime.vmMu.Lock()
	defer runtime.vmMu.Unlock()
	if vm == runtime.vm && !runtime.closed {
		if denied {
			runtime.permissionFailures = min(runtime.permissionFailures+1, 3)
		} else if status != 0 {
			runtime.permissionFailures = 0
			if status == http.StatusOK {
				runtime.permissionRecoveries = 0
				runtime.permissionRetryAfter = time.Time{}
			}
		}
		if runtime.permissionFailures == 3 && runtime.refreshing == nil {
			now := time.Now()
			switch {
			case now.Before(runtime.permissionRetryAfter):
			case runtime.permissionRecoveries >= 2:
				runtime.permissionRecoveries = 0
				runtime.permissionRetryAfter = now.Add(10 * time.Minute)
				slog.Warn("WAA 验证实例连续恢复无效，暂停自动恢复10分钟")
			case now.Sub(runtime.permissionRefreshAt) >= time.Minute:
				runtime.permissionRefreshAt = now
				runtime.permissionRecoveries++
				runtime.permissionFailures = 0
				runtime.vmExpires = time.Time{}
				slog.Warn("WAA 连续权限403，更新验证实例", "failures", 3)
				runtime.refreshVM()
			}
		}
	}
	if runtime.vmRequests[vm] > 1 {
		runtime.vmRequests[vm]--
	} else {
		delete(runtime.vmRequests, vm)
		if vm != runtime.vm {
			runtime.closeVM(vm)
		}
	}
}
