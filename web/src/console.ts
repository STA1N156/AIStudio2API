import { computed, reactive, ref, shallowRef, watch } from 'vue'
import { api, openAdminEvents } from '@/api'
import { useI18n } from '@/i18n'
import type {
  Account,
  AccountTask,
  AdminEvent,
  AdminLog,
  Cooldown,
  Model,
  RequestSummary,
  ServiceConfig,
  ServiceStatus,
  UpdateStatus,
} from '@/types'

const { t, errorText } = useI18n()

// status 为生成服务状态，null 表示管理接口不可达
const status = ref<ServiceStatus | null>(null)
const logs = shallowRef<AdminLog[]>([])
const accounts = shallowRef<Account[]>([])
// accountTasks 是服务端运行中与已结束、尚未关闭的添加或重新登录账户任务
const accountTasks = ref<AccountTask[]>([])
const models = shallowRef<Model[]>([])
const cooldowns = shallowRef<Cooldown[]>([])
// requests 保存当前活动请求与页面保留的近期记录，每次变化替换整个数组
const requests = shallowRef<RequestSummary[]>([])
const config = ref<ServiceConfig | null>(null)
const update = ref<UpdateStatus | null>(null)
const startPending = ref(false)
const stopPending = ref(false)
const launchCancellationRequested = ref(false)
const notice = reactive({ message: '', tone: 'success' as 'success' | 'error' })
const loading = reactive({
  status: true,
  accounts: true,
  models: true,
  requests: true,
  cooldowns: true,
  config: true,
})
const errors = reactive({ accounts: '', models: '', requests: '', cooldowns: '', config: '' })
// pendingDelete 为撤销时限内尚未提交的账户删除
const pendingDelete = shallowRef<{ accounts: Account[]; timer: number } | null>(null)
const deletingAccounts = ref(new Set<string>())
const visibleAccounts = computed(() => {
  const pending = pendingDelete.value
  const deleting = deletingAccounts.value
  if (!pending && deleting.size === 0) return accounts.value
  const hidden = new Set(pending?.accounts.map((account) => account.id))
  return accounts.value.filter((account) => !hidden.has(account.id) && !deleting.has(account.id))
})

// serviceState 为界面显示的生成服务状态
const serviceState = computed<'unavailable' | 'running' | 'launching' | 'stopped'>(() => {
  if (status.value === null) return 'unavailable'
  if (status.value.state === 'RUNNING') return 'running'
  if (status.value.state === 'LAUNCHING') return 'launching'
  if (startPending.value && !launchCancellationRequested.value) return 'launching'
  return 'stopped'
})

let eventConnection: EventSource | undefined
// consoleGeneration 为 startConsole 与 stopConsole 的调用序号，离开后才完成的初始化据此不再订阅事件
let consoleGeneration = 0
let noticeTimer: number | undefined
let pendingLogs: AdminLog[] = []
let logFlushTimer: number | undefined
let initialAccountsTimer: number | undefined
const pendingRequests = new Map<string, RequestSummary>()
let requestFlushTimer: number | undefined

// showNotice 显示一次操作结果，成功提示 3.2 秒后关闭，错误提示保留到手动关闭或下一条提示
function showNotice(message: string, tone: 'success' | 'error'): void {
  notice.message = message
  notice.tone = tone
  window.clearTimeout(noticeTimer)
  if (tone === 'success') noticeTimer = window.setTimeout(closeNotice, 3200)
}

// closeNotice 关闭当前提示
function closeNotice(): void {
  window.clearTimeout(noticeTimer)
  notice.message = ''
}

async function loadStatus(): Promise<void> {
  try {
    status.value = await api.status()
  } catch {
    status.value = null
  } finally {
    loading.status = false
  }
}

async function loadAccounts(): Promise<void> {
  loading.accounts = accounts.value.length === 0
  errors.accounts = ''
  const before = accounts.value
  try {
    const snapshot = await api.accounts()
    if (accounts.value === before) accounts.value = snapshot
  } catch (error) {
    if (accounts.value === before) errors.accounts = errorText(error)
  } finally {
    loading.accounts = false
  }
}

async function loadModels(): Promise<void> {
  loading.models = models.value.length === 0
  errors.models = ''
  try {
    models.value = normalizeModels(await api.models())
  } catch (error) {
    errors.models = errorText(error)
  } finally {
    loading.models = false
  }
}

function normalizeModels(items: Model[]): Model[] {
  return items.map((model) => ({ ...model, methods: model.methods ?? [] }))
}

async function loadCooldowns(): Promise<void> {
  loading.cooldowns = cooldowns.value.length === 0
  errors.cooldowns = ''
  try {
    cooldowns.value = await api.cooldowns()
  } catch (error) {
    errors.cooldowns = errorText(error)
  } finally {
    loading.cooldowns = false
  }
}

async function loadRequests(): Promise<void> {
  loading.requests = requests.value.length === 0
  errors.requests = ''
  const before = requests.value
  try {
    const snapshot = await api.requests()
    if (requests.value === before && pendingRequests.size === 0) applyRequestSnapshot(snapshot)
  } catch (error) {
    errors.requests = errorText(error)
  } finally {
    loading.requests = false
  }
}

async function loadConfig(): Promise<void> {
  loading.config = config.value === null
  errors.config = ''
  try {
    config.value = await api.config()
  } catch (error) {
    errors.config = errorText(error)
  } finally {
    loading.config = false
  }
}

// loadAccountData 刷新账户、模型目录与服务状态
async function loadAccountData(): Promise<void> {
  await Promise.all([loadAccounts(), loadModels(), loadStatus()])
}

// loadRequestData 刷新请求列表与冷却
async function loadRequestData(): Promise<void> {
  await Promise.all([loadRequests(), loadCooldowns()])
}

// deleteAccounts 隐藏账户并在撤销时限结束后删除，新的删除会先提交上一批
function deleteAccounts(accounts: Account[]): void {
  void commitDelete()
  pendingDelete.value = { accounts, timer: window.setTimeout(() => void commitDelete(), 6000) }
}

// undoDelete 撤销尚未提交的账户删除
function undoDelete(): void {
  if (pendingDelete.value === null) return
  window.clearTimeout(pendingDelete.value.timer)
  pendingDelete.value = null
}

// commitDelete 立即提交等待中的账户删除，页面关闭时使用 keepalive 请求
async function commitDelete(keepalive = false): Promise<void> {
  const pending = pendingDelete.value
  if (pending === null) return
  window.clearTimeout(pending.timer)
  pendingDelete.value = null
  const ids = pending.accounts.map((account) => account.id)
  deletingAccounts.value = new Set([...deletingAccounts.value, ...ids])
  const results = await Promise.allSettled(ids.map((id) => api.deleteAccount(id, keepalive)))
  const failed = results.find((result) => result.status === 'rejected')
  if (failed !== undefined) showNotice(errorText(failed.reason), 'error')
  try {
    await loadAccountData()
  } finally {
    const deleting = new Set(deletingAccounts.value)
    for (const id of ids) deleting.delete(id)
    deletingAccounts.value = deleting
  }
}

// flushDelete 在页面隐藏时提交等待中的删除
function flushDelete(): void {
  void commitDelete(true)
}

async function startService(): Promise<void> {
  startPending.value = true
  launchCancellationRequested.value = false
  try {
    status.value = await api.startService()
    if (launchCancellationRequested.value || status.value.state !== 'RUNNING') return
    showNotice(t('app.started'), 'success')
    await Promise.all([loadAccounts(), loadModels(), loadCooldowns()])
  } catch (error) {
    if (!launchCancellationRequested.value) showNotice(errorText(error), 'error')
    await loadStatus()
  } finally {
    startPending.value = false
  }
}

// retryCamoufox 在后台重新下载 Camoufox，从已下载的部分继续
async function retryCamoufox(): Promise<void> {
  try {
    status.value = await api.downloadCamoufox()
  } catch (error) {
    showNotice(errorText(error), 'error')
  }
}

// statusTimer 在资源下载或账户任务进行中每秒刷新服务状态。
let statusTimer: number | undefined
watch(
  () =>
    status.value?.camoufox.preparing === true ||
    status.value?.geoip.preparing === true ||
    accountTasks.value.some((task) => task.state === 'running'),
  (polling) => {
    window.clearInterval(statusTimer)
    statusTimer = polling ? window.setInterval(() => void loadStatus(), 1000) : undefined
  },
)

async function stopService(): Promise<void> {
  launchCancellationRequested.value = serviceState.value === 'launching'
  stopPending.value = true
  try {
    status.value = await api.stopService()
    showNotice(t('app.stopped'), 'success')
    await Promise.all([loadAccounts(), loadModels(), loadCooldowns(), loadRequests()])
  } catch (error) {
    showNotice(errorText(error), 'error')
    await loadStatus()
  } finally {
    stopPending.value = false
  }
}

function flushLogs(): void {
  logFlushTimer = undefined
  logs.value = logs.value.concat(pendingLogs).slice(-2000)
  pendingLogs = []
}

function resetLogs(): void {
  pendingLogs = []
  window.clearTimeout(logFlushTimer)
  logFlushTimer = undefined
  logs.value = []
}

async function clearLogs(): Promise<void> {
  try {
    await api.clearLogs()
    resetLogs()
  } catch (error) {
    showNotice(errorText(error), 'error')
  }
}

// requestHistoryLimit 是请求列表保留的请求数，超出时去掉最早结束的请求
const requestHistoryLimit = 512

function applyRequestSnapshot(active: RequestSummary[]): void {
  const history = requests.value
    .filter((request) => request.state !== 'queued' && request.state !== 'running')
    .slice(0, Math.max(0, requestHistoryLimit - active.length))
  requests.value = [...active, ...history]
}

function activeRequest(request: RequestSummary): boolean {
  return request.state === 'queued' || request.state === 'running'
}

function flushRequestUpdates(): void {
  window.clearTimeout(requestFlushTimer)
  requestFlushTimer = undefined
  if (pendingRequests.size === 0) return
  const existing = requests.value.map((request) => {
    const updated = pendingRequests.get(request.id)
    pendingRequests.delete(request.id)
    return updated ?? request
  })
  const next = [...Array.from(pendingRequests.values()).reverse(), ...existing]
  pendingRequests.clear()
  let historySlots = requestHistoryLimit
  for (const request of next) if (activeRequest(request)) historySlots--
  requests.value = next.filter((request) => activeRequest(request) || historySlots-- > 0)
}

// updateAccount 用接口返回的账户替换列表中的同一账户
function updateAccount(account: Account): void {
  const index = accounts.value.findIndex((item) => item.id === account.id)
  if (index !== -1) {
    const updated = accounts.value.slice()
    updated[index] = account
    accounts.value = updated
  }
}

// waitForRestart 在线更新后等新进程接管再刷新页面：状态接口返回其他版本或要求重新登录都表示旧进程已退出
function waitForRestart(previous = status.value?.version): void {
  eventConnection?.close()
  window.setTimeout(async () => {
    const response = await fetch('/api/status', { cache: 'no-store' }).catch(() => undefined)
    const current: ServiceStatus | undefined = response?.ok
      ? await response.json().catch(() => undefined)
      : undefined
    if (response?.status === 401 || (current !== undefined && current.version !== previous)) {
      window.location.reload()
      return
    }
    waitForRestart(previous)
  }, 1000)
}

function handleAdminEvent(event: AdminEvent): void {
  if (event.type === 'status') {
    status.value = event.data
    return
  }
  if (event.type === 'log') {
    pendingLogs.push(event.data)
    if (logFlushTimer === undefined) logFlushTimer = window.setTimeout(flushLogs, 250)
    return
  }
  if (event.type === 'accounts') {
    window.clearTimeout(initialAccountsTimer)
    initialAccountsTimer = undefined
    accounts.value = event.data.accounts
    loading.accounts = false
    errors.accounts = ''
    return
  }
  if (event.type === 'account_updates') {
    const changed = new Map(event.data.map((account) => [account.id, account]))
    accounts.value = accounts.value.map((account) => changed.get(account.id) ?? account)
    return
  }
  if (event.type === 'models') {
    models.value = normalizeModels(event.data.models)
    return
  }
  if (event.type === 'cooldowns') {
    cooldowns.value = event.data
    return
  }
  if (event.type === 'account_tasks') {
    accountTasks.value = event.data.tasks
    return
  }
  if (event.type === 'requests') {
    flushRequestUpdates()
    applyRequestSnapshot(event.data)
    return
  }
  pendingRequests.set(event.data.id, event.data)
  if (requestFlushTimer === undefined)
    requestFlushTimer = window.setTimeout(flushRequestUpdates, 150)
}

// startConsole 加载全部管理数据并订阅管理事件
async function startConsole(): Promise<void> {
  const generation = ++consoleGeneration
  window.addEventListener('pagehide', flushDelete)
  eventConnection = openAdminEvents(handleAdminEvent, resetLogs)
  // The stream already includes the initial account list. HTTP is a fallback for slow or blocked streams.
  if (accounts.value.length === 0) {
    initialAccountsTimer = window.setTimeout(() => void loadAccounts(), 2500)
  }
  await Promise.all([loadStatus(), loadModels(), loadCooldowns(), loadRequests(), loadConfig()])
  if (generation !== consoleGeneration) return
  api.updateStatus().then(
    (value) => (update.value = value),
    () => undefined,
  )
}

// stopConsole 关闭事件订阅并提交等待中的删除
function stopConsole(): void {
  consoleGeneration++
  eventConnection?.close()
  eventConnection = undefined
  window.clearTimeout(logFlushTimer)
  window.clearTimeout(initialAccountsTimer)
  initialAccountsTimer = undefined
  window.clearTimeout(requestFlushTimer)
  requestFlushTimer = undefined
  pendingRequests.clear()
  window.clearTimeout(noticeTimer)
  notice.message = ''
  window.removeEventListener('pagehide', flushDelete)
  flushDelete()
}

// useConsole 返回管理端共享的服务数据与操作
export function useConsole() {
  return {
    status,
    logs,
    accounts,
    accountTasks,
    visibleAccounts,
    models,
    cooldowns,
    requests,
    config,
    update,
    loading,
    errors,
    notice,
    pendingDelete,
    serviceState,
    startPending,
    stopPending,
    showNotice,
    closeNotice,
    loadAccountData,
    loadRequestData,
    updateAccount,
    deleteAccounts,
    undoDelete,
    commitDelete,
    startService,
    stopService,
    retryCamoufox,
    clearLogs,
    waitForRestart,
    startConsole,
    stopConsole,
  }
}
