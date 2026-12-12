<script setup lang="ts">
import { useRoute } from 'vue-router'
import NetworkNodesPane from '../../network-nodes/NetworkNodesPane.vue'
import ServiceNavigationPane from '../../devices/ServiceNavigationPane.vue'
import DevicesPane from '../../devices/DevicesPane.vue'
import { computed, defineAsyncComponent, h, nextTick, onUnmounted, reactive, ref, shallowRef, watch } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { ArrowDown, CircleCheck, Delete, SwitchButton } from '@element-plus/icons-vue'
import { formatApiError } from '../../../lib/api-client'
import { clearDeviceData as clearDeviceDataApi, navigationServicesKey } from '../../devices/api'
import { clearNodeAttributes } from '../../network-nodes/attributes'
import { useHostStoreUiStore } from '../../../stores/ui'
import { queryClient as appQueryClient } from '../../../app/query-client'
import {
  createHost,
  createSource,
  deleteHost as deleteHostApi,
  deleteSource,
  executeAppAction,
  getAppConfig,
  getAppPortConfig,
  getAppInstallResult,
  getAuthStatus,
  getControllerInfo,
  login,
  logout as logoutApi,
  pairHost as pairHostApi,
  queueNativeAgentUpdate,
  refreshSource,
  resolveInterruptedExecutionTask,
  updateHost,
  setNetworkEntry
} from '../api'
import { appKey, canRecoverFailedUninstall, getAppPermissions, recoveredUninstallStatus } from '../rules'
import { useHostStoreData } from '../composables/useHostStoreData'
import { currentAppTask, taskActive } from '../task-status'
import SidebarNav from '../components/SidebarNav.vue'
import HostListPane from '../components/HostListPane.vue'
import StorePane from '../components/StorePane.vue'
import AddHostDialog from '../components/AddHostDialog.vue'
import HostEditorDialog from '../components/HostEditorDialog.vue'
import SourceSettingsDialog from '../components/SourceSettingsDialog.vue'
import DockerResourceDrawer from '../components/DockerResourceDrawer.vue'
import AppConfigDialog from '../components/AppConfigDialog.vue'
import type {
  AgentUpdateAction,
  AppAction,
  AppConfig,
  AppInstallResult,
  AppRef,
  CatalogApp,
  CatalogSource,
  ExecutionTask,
  Host,
  HostHealthStatus
} from '../types'

// 网络地图依赖 Cesium/WebGL，必须从工作台首屏拆分；只有进入地图菜单时才下载。
const NetworkMapPane = defineAsyncComponent({
  loader: () => import('../../network-map/NetworkMapPane.vue'),
  loadingComponent: {
    setup: () => () => h('div', {
      role: 'status',
      style: {
        flex: '1 1 auto', minHeight: '320px', display: 'grid', placeItems: 'center',
        padding: '24px', color: 'var(--ent-muted)'
      }
    }, '正在后台加载网络地图页面…')
  },
  errorComponent: {
    setup: () => () => h('div', {
      role: 'alert',
      style: {
        flex: '1 1 auto', minHeight: '320px', display: 'grid', placeItems: 'center',
        padding: '24px', color: 'var(--ent-muted)'
      }
    }, '网络地图页面加载失败，请刷新页面重试。')
  },
  delay: 0,
  timeout: 60_000,
  onError: (_error, retry, fail, attempts) => {
    if (attempts <= 2) retry()
    else fail()
  }
})

const route = useRoute()
const isNetworkPage = computed(() => route.path === '/network-nodes')
const isNavigationPage = computed(() => route.path === '/navigation')
const isDevicesPage = computed(() => route.path === '/devices')
const isMapPage = computed(() => route.path === '/network-map')
const pageTitle = computed(() => isNavigationPage.value ? '服务导航' : isNetworkPage.value ? '网络节点'
  : isDevicesPage.value ? '设备列表' : isMapPage.value ? '网络地图' : '主机商店')
watch(pageTitle, title => { document.title = 'EasyNetTopo · ' + title }, { immediate: true })
const isStorePage = computed(() => route.path === '/host-store')
const ui = useHostStoreUiStore()
const queryClient = useQueryClient()
const authQuery = useQuery({
  queryKey: ['auth-status'],
  queryFn: getAuthStatus,
  retry: 0,
  refetchOnWindowFocus: false
})
const authenticated = computed(() => authQuery.data.value?.authenticated ?? false)
const initialized = computed(() => authQuery.data.value?.initialized ?? false)
const authLoading = computed(() => authQuery.isPending.value)
const authError = computed(() => authQuery.isError.value ? errorMessage(authQuery.error.value) : '')

const loginForm = reactive({ username: 'admin', password: '' })
const loginMutation = useMutation({
  mutationFn: () => login(loginForm.username.trim(), loginForm.password),
  onSuccess: async () => {
    loginForm.password = ''
    await authQuery.refetch()
    ElMessage.success('登录成功')
  },
  onError: error => ElMessage.error(errorMessage(error))
})
// Vue 模板对普通对象内的 Ref 不自动解包，先转换为顶层布尔响应式状态。
const loginPending = computed(() => loginMutation.isPending.value)
const controllerQuery = useQuery({
  queryKey: ['controller-info'],
  queryFn: getControllerInfo,
  enabled: authenticated,
  retry: 0
})
const controllerId = computed(() => controllerQuery.data.value?.controller_id || '')
function changeThemeMode(value: string) {
  if (value === 'system' || value === 'light' || value === 'dark') ui.setThemeMode(value)
}

const selectedHostId = computed(() => ui.selectedHostId)
const pendingAction = ref<{
  hostId: string
  appKey: string
  action: AppAction
  appName: string
  errors: number
} | null>(null)
const shouldPoll = computed(() => !!pendingAction.value)
const dockerOpen = ref(false)
const agentMaintenance = ref<{
  hostId: string; action: AgentUpdateAction; state: 'waiting' | 'timeout'; startedAt: string
} | null>(null)
const agentUpdating = computed(() => agentMaintenance.value?.hostId === selectedHostId.value &&
  agentMaintenance.value.state === 'waiting')
const agentMaintenanceForHost = computed(() => {
  const job = agentMaintenance.value
  return job?.hostId === selectedHostId.value ? { state: job.state, action: job.action } : null
})
const agentUpdateBusy = ref(false)
let upgradeDeadline: ReturnType<typeof setTimeout> | null = null
const data = useHostStoreData(selectedHostId, authenticated, shouldPoll, agentUpdating, isStorePage)
const { selfUpdatePending } = data
const selfUpdateDialog = ref<HTMLDialogElement | null>(null)
watch(selfUpdateDialog, dialog => dialog?.showModal())

async function refreshAfterSelfUpdate() {
  if (!selfUpdatePending.value) return
  selfUpdateDialog.value?.close()
  selfUpdatePending.value = false
  await nextTick()
  window.location.reload()
}

function handleSelfUpdatePointerMove(event: PointerEvent) {
  if (event.pointerType === 'mouse') void refreshAfterSelfUpdate()
}


const hosts = data.hosts
const executionTasks = data.tasks
const sources = data.sources
const selectedHost = data.selectedHost

// 初始化凭据只保留在当前弹窗的内存；不进入 Pinia、Vue Query、任务记录或 URL。
const installResultOpen = ref(false)
const installResultTarget = shallowRef<{ host: Host; app: AppRef & { name: string } } | null>(null)
const installResultData = shallowRef<AppInstallResult | null>(null)
const installResultLoading = ref(false)
const installResultError = ref('')
const installTokenVisible = ref(false)
let installResultGeneration = 0

function clearInstallResult() {
  installResultGeneration++
  installResultTarget.value = null
  installResultData.value = null
  installResultLoading.value = false
  installResultError.value = ''
  installTokenVisible.value = false
}
watch(installResultOpen, open => { if (!open) clearInstallResult() }, { flush: 'sync' })
watch([selectedHostId, () => selectedHost.value?.agent_id, () => selectedHost.value?.endpoint, isStorePage, authenticated], () => {
  installResultOpen.value = false
  clearInstallResult()
}, { flush: 'sync' })
onUnmounted(clearInstallResult)

async function refreshInstallResult() {
  const target = installResultTarget.value
  if (!target || !isCurrentTarget(target.host) || !isStorePage.value || !installResultOpen.value) return
  const generation = ++installResultGeneration
  const current = () => generation === installResultGeneration && installResultOpen.value &&
    isStorePage.value && isCurrentTarget(target.host)
  installResultData.value = null
  installTokenVisible.value = false
  installResultError.value = ''
  installResultLoading.value = true
  try {
    const result = await getAppInstallResult(target.host.id, target.app)
    if (current()) installResultData.value = result
  } catch {
    if (current()) installResultError.value = '暂时无法获取初始化信息。请检查服务运行状态和 Agent 版本后刷新。'
  } finally {
    if (current()) installResultLoading.value = false
  }
}

function openInstallResult(host: Host, app: AppRef & { name: string }) {
  if (!isCurrentTarget(host) || !isStorePage.value) return
  clearInstallResult()
  installResultTarget.value = { host, app }
  installResultOpen.value = true
  void refreshInstallResult()
}

function handleInstallResult(app: CatalogApp) {
  const host = selectedHost.value
  const row = data.statusByKey.value[appKey(app)]
  if (host && row?.install_result_available && row.managed && row.allowed &&
    !row.external && row.state === 'running' && row.result === 'succeeded') {
    openInstallResult(host, app)
  }
}

async function copyInstallToken() {
  const token = installResultData.value?.auth.setup_token
  if (!token) return
  try {
    if (!navigator.clipboard) throw new Error()
    await navigator.clipboard.writeText(token)
    ElMessage.success('初始化令牌已复制')
  } catch {
    installTokenVisible.value = true
    ElMessage.info('当前浏览器无法自动复制，请选中令牌手动复制。')
  }
}
const rows = data.rows
const visibleApps = data.visibleApps
const snapshot = computed(() => data.snapshotQuery.data.value || null)
const snapshotLoading = computed(() => data.snapshotQuery.isFetching.value)
const snapshotError = computed(() =>
  data.snapshotQuery.isError.value ? errorMessage(data.snapshotQuery.error.value) : ''
)
const statusError = computed(() =>
  data.statusQuery.isError.value ? errorMessage(data.statusQuery.error.value) : ''
)
const marketLoading = computed(() => data.appsQuery.isLoading.value || data.statusQuery.isLoading.value)
const dockerInventory = computed(() => data.dockerQuery.data.value)
const dockerLoading = computed(() => data.dockerQuery.isFetching.value)
const dockerError = computed(() =>
  data.dockerQuery.isError.value ? errorMessage(data.dockerQuery.error.value) : ''
)
const healthStatus = computed<HostHealthStatus>(() => {
  if (!selectedHost.value?.agent_id) return 'unpaired'
  if (agentUpdating.value) return 'checking'
  if (agentMaintenanceForHost.value?.state === 'timeout') return 'error'
  if (snapshotLoading.value) return 'checking'
  if (snapshotError.value) return 'error'
  if (snapshot.value) return 'online'
  return 'paired'
})
const refreshing = computed(() =>
  data.hostsQuery.isFetching.value || data.snapshotQuery.isFetching.value ||
  data.statusQuery.isFetching.value
)
const pendingKey = computed(() => pendingAction.value?.appKey || '')

// 仅保存当前浏览器已核实无资源的卡片显示偏好，不删除服务端任务审计记录。
const recoveredStorageKey = 'easynettopo-recovered-uninstall-cards'
function loadRecoveredUninstalls(): string[] {
  try {
    const value: unknown = JSON.parse(localStorage.getItem(recoveredStorageKey) || '[]')
    return Array.isArray(value) ? value.filter((item): item is string =>
      typeof item === 'string' && item.length <= 300).slice(-256) : []
  } catch { return [] }
}
const recoveredUninstallCards = ref<string[]>(loadRecoveredUninstalls())
function setRecovered(hostId: string, key: string, enabled: boolean) {
  const marker = hostId + '|' + key
  const next = recoveredUninstallCards.value.filter(item => item !== marker)
  if (enabled) next.push(marker)
  recoveredUninstallCards.value = next.slice(-256)
  try { localStorage.setItem(recoveredStorageKey, JSON.stringify(recoveredUninstallCards.value)) }
  catch { /* 本地存储不可用时保留本次会话状态 */ }
}
async function recoverFailedUninstall(hostId: string, app: CatalogApp): Promise<boolean> {
  const [statusResult, dockerResult] = await Promise.allSettled([
    data.statusQuery.refetch(), data.dockerQuery.refetch()
  ])
  if (hostId !== selectedHostId.value ||
      statusResult.status !== 'fulfilled' || statusResult.value.isError ||
      dockerResult.status !== 'fulfilled' || dockerResult.value.isError) return false
  const row = statusResult.value.data?.find(item => appKey(item) === appKey(app))
  const inventory = dockerResult.value.data
  const task = currentAppTask(data.tasks.value, hostId, app.source_id, app.app_id)
  if (task && (taskActive(task) || task.state === 'interrupted')) return false
  if (!canRecoverFailedUninstall(row, inventory, app.app_id)) return false
  setRecovered(hostId, appKey(app), true)
  return true
}

const addHostOpen = ref(false)
const addHostSaving = ref(false)
const editorOpen = ref(false)
const editorHost = ref<Host | null>(null)
const editorSaving = ref(false)
const pairing = ref(false)
const sourceSettingsOpen = ref(false)
const sourceSaving = ref(false)
const busySourceId = ref('')
const deletingSourceId = ref('')
const actionBusyKeys = reactive(new Set<string>())
const loadingConfig = shallowRef<{ host: Host; app: CatalogApp } | null>(null)
let hostContextVersion = 0
const dataManagementDialogOpen = ref(false)
const dataClearBusy = ref<'' | 'nodes' | 'devices'>('')
const configDialogOpen = ref(false)
const configState = ref<{ host: Host; app: CatalogApp; config: AppConfig; editPorts?: boolean } | null>(null)

const configApp = computed(() => configState.value?.app || null)
const configRevision = computed(() => configState.value?.config.revision || '')
const configFields = computed(() => configState.value?.config.config || [])

// 仅收到原生 Agent 重启后的新进程标识，才认为主机重新连通。
// 未观察到重启则持续等待，超时只显示故障排查信息，不误报更新成功。
watch(() => data.snapshotQuery.dataUpdatedAt.value, () => {
  const job = agentMaintenance.value
  if (!job || job.hostId !== selectedHostId.value ||
    data.snapshotQuery.isError.value) return
  const started = data.snapshotQuery.data.value?.agent_started_at
  if (!started || started === job.startedAt) return
  if (upgradeDeadline) clearTimeout(upgradeDeadline)
  upgradeDeadline = null
  agentMaintenance.value = null
  ElMessage.info('EasyHostAgent 已重启并恢复连接；请核对发布版本及主机日志确认更新结果。')
})

const agentCanUpdate = computed(() => {
  const host = selectedHost.value
  if (!host?.agent_id || !snapshot.value?.agent_started_at || snapshotError.value) return false
  const task = currentAppTask(data.tasks.value, host.id, 'native', 'easyhostagent')
  return !agentUpdateBusy.value && !agentMaintenanceForHost.value && !taskActive(task) && task?.state !== 'interrupted'
})
// 强制更新必须能覆盖历史排队、执行中或中断的 Agent 更新任务；
// 只要求 Agent 当前可连接，远端会负责停止旧维护任务。
const agentCanForceUpdate = computed(() => {
  const host = selectedHost.value
  return !!host?.agent_id && !!snapshot.value?.agent_started_at &&
    !snapshotError.value && !agentUpdateBusy.value
})

let confirmingAgentUpdate = false
async function requestAgentUpdate(action: AgentUpdateAction) {
  const host = selectedHost.value
  const startedAt = snapshot.value?.agent_started_at
  const canStart = () => action === 'force-update' ? agentCanForceUpdate.value : agentCanUpdate.value
  if (confirmingAgentUpdate) return
  if (!host || !startedAt || !canStart()) {
    ElMessage.warning('需先连接支持远程更新的 EasyHostAgent，并确认主机快照可用。')
    return
  }
  const contextVersion = hostContextVersion
  confirmingAgentUpdate = true
  try {
    await ElMessageBox.confirm(
      '即将在主机「' + host.name + '」（' + host.endpoint + '）上执行 EasyHostAgent ' +
      (action === 'force-update'
        ? '强制更新（取消此前 EasyHostAgent 更新任务，包括中断任务；停止远端旧更新进程，并重新下载校验 Release）'
        : '更新') +
      '。系统会将本次操作写入持久化任务记录并重启 Agent，期间短暂断联属正常现象。超过 10 分钟仍未观察到重启并重新连接，页面会保留任务状态供排查。是否继续？',
      '确认更新 EasyHostAgent',
      { type: 'warning', confirmButtonText: '发送更新指令', cancelButtonText: '取消' }
    )
  } catch {
    return
  } finally {
    confirmingAgentUpdate = false
  }
  if (contextVersion !== hostContextVersion || !canStart()) return
  agentUpdateBusy.value = true
  try {
    const response = await queueNativeAgentUpdate(host.id, action)
    if (response.state !== 'queued') throw new Error('更新任务未成功入队')
    await data.tasksQuery.refetch()
    if (upgradeDeadline) clearTimeout(upgradeDeadline)
    agentMaintenance.value = { hostId: host.id, action, state: 'waiting', startedAt }
    upgradeDeadline = setTimeout(() => {
      if (agentMaintenance.value?.hostId === host.id &&
        agentMaintenance.value.state === 'waiting') {
        agentMaintenance.value = { ...agentMaintenance.value, state: 'timeout' }
      }
      upgradeDeadline = null
    }, 10 * 60 * 1000)
    ElMessage.info(action === 'force-update'
      ? '强制更新任务已入队，旧的 Agent 更新任务已被本次任务替代。'
      : '更新任务已入队。Agent 将自动重启，短暂断联不视为失败。')
  } catch (error) {
    ElMessage.error('发送 EasyHostAgent 更新指令失败：' + errorMessage(error))
  } finally {
    agentUpdateBusy.value = false
  }
}

onUnmounted(() => {
  if (upgradeDeadline) clearTimeout(upgradeDeadline)
})


// 仅自动关联来自可信固定 Git 清单、且 Compose 路径和脚本通过 Agent 核验的原有部署。
const autoLinkAttempts = new Set<string>()
const autoLinking = ref(false)
watch(() => data.statusQuery.data.value, async rows => {
  const host = selectedHost.value
  if (!rows?.length || !host?.agent_id || autoLinking.value || pendingAction.value || actionBusyKeys.size || agentUpdating.value) return
  const apps = new Map(data.deployableApps.value.map(app => [appKey(app), app]))
  const candidates = rows.filter(row => row.external && row.adoptable &&
    row.blocked_reason === 'adoption_required')
  if (!candidates.length) return
  autoLinking.value = true
  let updated = false
  try {
    for (const row of candidates) {
      if (selectedHostId.value !== host.id) break
      const app = apps.get(appKey(row))
      if (!app?.revision || app.native_install) continue
      const key = host.id + ':' + appKey(app) + ':' + app.revision
      if (autoLinkAttempts.has(key)) continue
      autoLinkAttempts.add(key)
      try {
        await executeAppAction(host.id, 'adopt', {
          source_id: app.source_id, app_id: app.app_id, revision: app.revision
        })
        updated = true
      } catch (error) {
        if (selectedHostId.value === host.id) {
          ElMessage.warning(app.name + ' 自动关联失败：' + errorMessage(error))
        }
      }
    }
  } finally {
    autoLinking.value = false
    if (updated && selectedHostId.value === host.id) await data.statusQuery.refetch()
  }
}, { immediate: true })


watch(hosts, items => {
  if (!items.some(host => host.id === ui.selectedHostId)) {
    ui.selectHost(items[0]?.id || '')
  }
}, { immediate: true })

watch(selectedHostId, () => {
  pendingAction.value = null
  dockerOpen.value = false
})

// 目标身份或工作页面变化后，先使在途配置和待确认操作失效。
watch([selectedHostId, () => selectedHost.value?.agent_id, () => selectedHost.value?.endpoint, isStorePage, authenticated], () => {
  hostContextVersion++
  loadingConfig.value = null
  configState.value = null
  configDialogOpen.value = false
}, { flush: 'sync' })

// 即使连续重试返回相同的失败记录，也要在新一轮状态查询完成后解除等待。
watch(() => data.statusQuery.dataUpdatedAt.value, async () => {
  const result = data.statusQuery.data.value
  const job = pendingAction.value
  if (!job || job.hostId !== selectedHostId.value || !result) return
  const row = result.find(item => appKey(item) === job.appKey)
  const expectedAction = job.action === 'force_update' ? 'update' : job.action
  if (!row || row.action !== expectedAction || !row.result || row.result === 'running') return

  pendingAction.value = null
  const nativeInstall = row.mode === 'macos_homebrew'
  if (!nativeInstall) void data.dockerQuery.refetch()
  if (row.result === 'failed') {
    const app = data.catalogApps.value.find(item => appKey(item) === job.appKey)
    const restored = job.action === 'uninstall' && app
      ? await recoverFailedUninstall(job.hostId, app) : false
    if (restored) ElMessage.warning(job.appName + ' 卸载失败，但确认远端已无应用资源；卡片已恢复待安装状态')
    else ElMessage.error(job.appName + ' ' + actionName(job.action) + '失败：' +
      (row.message || '请检查 Agent 执行状态') +
      (job.action === 'uninstall' ? '；仍有资源或状态未核实，已保留实际安装信息' : ''))
  } else if (row.result === 'unknown') {
    ElMessage.warning(job.appName + ' 操作结果未知，请核对目标主机实际状态')
  } else if (row.result === 'succeeded' &&
    (job.action === 'uninstall' ? row.state === 'not_installed' : row.state === (nativeInstall ? 'installed' : 'running'))) {
    ElMessage.success(job.appName + ' ' + actionName(job.action) + '成功')
    const host = selectedHost.value
    if (job.action === 'install' && host && row.install_result_available && row.managed && row.allowed && !row.external) {
      openInstallResult(host, { source_id: row.source_id, app_id: row.app_id, name: job.appName })
    }
  } else {
    ElMessage.warning(job.appName + ' 脚本执行完成，但当前状态为「' + stateName(row.state) + '」，请核查')
  }
})

watch(() => data.statusQuery.errorUpdatedAt.value, (updatedAt, previous) => {
  const job = pendingAction.value
  if (!updatedAt || updatedAt === previous || !job) return
  job.errors += 1
  if (job.errors >= 3) {
    pendingAction.value = null
    ElMessage.warning('无法获取操作最终结果。恢复主机连接后请刷新状态，不能据此判断操作成功或失败。')
  }
})

function errorMessage(error: unknown) {
  return formatApiError(error)
}
function actionName(action: AppAction) {
  return ({ install: '安装', update: '更新', uninstall: '卸载', adopt: '接管', force_update: '强制更新', configure_ports: '端口配置' } as Record<AppAction, string>)[action]
}
function stateName(state: string) {
  return ({
    running: '运行中',
    installed: '已安装',
    stopped: '已停止',
    partial: '部分运行',
    not_installed: '未安装',
    unknown: '未知',
    missing: '容器缺失',
    external: '外部项目'
  } as Record<string, string>)[state] || state
}

async function resolveTask(task: ExecutionTask) {
  if (task.state !== 'interrupted') return
  const nativeAgent = task.source_id === 'native' && task.app_id === 'easyhostagent'
  try {
    await ElMessageBox.confirm(
      nativeAgent
        ? '请先确认目标主机的原生更新任务已经停止。系统将通过已配对 Agent 的启动标识验证是否在本次任务后重启：已重启则标记成功；否则按人工核实关闭为失败，并解除后续任务阻塞。'
        : '请先在目标主机检查 Docker / Agent，确认本次更新脚本确实已经停止。此操作只将无法确认的任务标记为失败，不代表更新成功，并会允许后续排队任务继续执行。',
      '确认解除主机任务阻塞',
      { type: 'warning', confirmButtonText: '已核实，解除阻塞', cancelButtonText: '取消' }
    )
  } catch {
    return
  }
  try {
    const result = await resolveInterruptedExecutionTask(task.id)
    await data.tasksQuery.refetch()
    if (result.state === 'succeeded') {
      ElMessage.success('已确认 Agent 重新启动并恢复连接，更新任务标记为成功，主机执行锁已释放。')
    } else {
      ElMessage.success('已关闭中断任务，后续队列可以继续执行。')
    }
  } catch (error) {
    ElMessage.error('解除任务阻塞失败：' + errorMessage(error))
  }
}

async function refreshAll() {
  autoLinkAttempts.clear()
  const tasks: Promise<unknown>[] = [data.hostsQuery.refetch(), data.tasksQuery.refetch()]
  if (selectedHost.value?.agent_id) {
    tasks.push(data.snapshotQuery.refetch(), data.statusQuery.refetch())
  }
  await Promise.allSettled(tasks)
}

async function openEditor(host: Host) {
  // 编辑前刷新主机记录，避免用过期缓存判断 Agent 地址是否已保存。
  try {
    await data.hostsQuery.refetch()
  } catch {
    // 刷新失败时仍可编辑当前记录；保存与配对仍由服务端校验。
  }
  editorHost.value = data.hosts.value.find(item => item.id === host.id) || host
  editorOpen.value = true
}
async function openDocker(host: Host) {
  ui.selectHost(host.id)
  // 先让切换主机的清理逻辑完成，避免旧主机状态将新打开的抽屉立即关闭。
  await nextTick()
  dockerOpen.value = true
}

async function submitNewHost(payload: { name: string; endpoint: string }) {
  addHostSaving.value = true
  try {
    const host = await createHost(payload)
    await data.hostsQuery.refetch()
    ui.selectHost(host.id)
    addHostOpen.value = false
    editorHost.value = host
    editorOpen.value = true
    ElMessage.success('主机登记成功。请继续核验 Agent 身份并完成配对。')
  } catch (error) {
    ElMessage.error('添加主机失败：' + errorMessage(error))
  } finally {
    addHostSaving.value = false
  }
}

const networkSaving = ref(false)
async function toggleNetworkEntry(host: Host) {
  if (networkSaving.value) return
  networkSaving.value = true
  try {
    await setNetworkEntry(host.id, !host.network_entry)
    await queryClient.invalidateQueries({ queryKey: ['hosts'] })
    ElMessage.success(host.network_entry ? '已取消组网入口' : '已设为组网入口，可在网络节点菜单查看数据')
  } catch (error) { ElMessage.error(errorMessage(error)) }
  finally { networkSaving.value = false }
}

async function saveHost(payload: { name: string; endpoint: string }) {
  const host = editorHost.value
  if (!host) return
  editorSaving.value = true
  try {
    const updated = await updateHost(host.id, payload)
    // PATCH 响应是服务端已保存的权威记录，先立即同步编辑器，避免旧 endpoint
    // 继续触发 endpointDirty 并阻止配对。
    editorHost.value = updated
    await queryClient.invalidateQueries({ queryKey: ['hosts'] })
    await data.hostsQuery.refetch()
    editorHost.value = data.hosts.value.find(item => item.id === host.id) || updated
    ElMessage.success('主机资料已保存，原有配对凭据保持不变。')
  } catch (error) {
    ElMessage.error('保存主机失败：' + errorMessage(error))
  } finally {
    editorSaving.value = false
  }
}

async function pairHost(payload: { agent_id: string; spki_sha256: string; pairing_code: string }) {
  const host = editorHost.value
  if (!host) return
  if (host.agent_id) {
    try {
      await ElMessageBox.confirm(
        '重新配对成功会替换 Agent 当前唯一有效控制端授权。请确认 Agent UUID 与 TLS 指纹已从目标主机可信终端核验。',
        '确认重新配对',
        { type: 'warning', confirmButtonText: '继续配对', cancelButtonText: '取消' }
      )
    } catch {
      return
    }
  }
  pairing.value = true
  try {
    await pairHostApi(host.id, payload)
    await queryClient.invalidateQueries({ queryKey: ['hosts'] })
    await queryClient.invalidateQueries({ queryKey: ['host-snapshot', host.id] })
    await queryClient.invalidateQueries({ queryKey: ['host-app-status', host.id] })
    editorOpen.value = false
    ElMessage.success('Agent 配对成功，可信来源中的应用无需单独授权。')
  } catch (error) {
    ElMessage.error('配对失败：' + errorMessage(error))
  } finally {
    pairing.value = false
  }
}

async function removeHost(host: Host) {
  const warning = host.agent_id
    ? '该操作只删除 EasyNetTopo 本地登记和已保存凭据，不会撤销 Agent 端授权、停止 Agent 或删除 Docker 应用。'
    : '该操作只删除 EasyNetTopo 的主机登记，不影响 Agent 或 Docker 应用。'
  try {
    await ElMessageBox.confirm(
      '确定从 EasyNetTopo 主机列表删除「' + host.name + '」？\n\n' + warning,
      '删除主机',
      { type: 'warning', confirmButtonText: '确认删除', cancelButtonText: '取消' }
    )
    await deleteHostApi(host.id)
    if (ui.selectedHostId === host.id) ui.selectHost('')
    await queryClient.invalidateQueries({ queryKey: ['hosts'] })
    ElMessage.success('主机已从 EasyNetTopo 删除。远端 Agent 和 Docker 应用未受影响。')
  } catch (error) {
    if (error !== 'cancel' && error !== 'close') {
      ElMessage.error('删除主机失败：' + errorMessage(error))
    }
  }
}

async function addSource(payload: { name: string; url: string; branch: string }) {
  sourceSaving.value = true
  try {
    await createSource(payload)
    await queryClient.invalidateQueries({ queryKey: ['catalog-sources'] })
    await queryClient.invalidateQueries({ queryKey: ['catalog-apps'] })
    ElMessage.success('应用源已添加，请手动同步以读取应用目录。')
  } catch (error) {
    ElMessage.error('添加应用源失败：' + errorMessage(error))
  } finally {
    sourceSaving.value = false
  }
}

async function syncSource(source: CatalogSource) {
  busySourceId.value = source.id
  try {
    const result = await refreshSource(source.id)
    await queryClient.invalidateQueries({ queryKey: ['catalog-sources'] })
    await queryClient.invalidateQueries({ queryKey: ['catalog-apps'] })
    await queryClient.invalidateQueries({ queryKey: ['host-app-status'] })
    ElMessage.success('应用源同步完成，发现 ' + result.app_count + ' 个应用。')
  } catch (error) {
    await queryClient.invalidateQueries({ queryKey: ['catalog-sources'] })
    ElMessage.error('应用源同步失败：' + errorMessage(error))
  } finally {
    busySourceId.value = ''
  }
}

async function removeSource(source: CatalogSource) {
  try {
    await ElMessageBox.confirm(
      '确认删除应用源「' + source.name + '」？这只会移除应用目录来源，不会卸载任何主机上已安装的应用。',
      '删除应用源',
      { type: 'warning', confirmButtonText: '确认删除', cancelButtonText: '取消' }
    )
    deletingSourceId.value = source.id
    await deleteSource(source.id)
    await queryClient.invalidateQueries({ queryKey: ['catalog-sources'] })
    await queryClient.invalidateQueries({ queryKey: ['catalog-apps'] })
    await queryClient.invalidateQueries({ queryKey: ['host-app-status'] })
    ElMessage.success('应用源已删除，已安装应用不受影响。')
  } catch (error) {
    if (error !== 'cancel' && error !== 'close') {
      ElMessage.error('删除应用源失败：' + errorMessage(error))
    }
  } finally {
    deletingSourceId.value = ''
  }
}

async function openInstallConfig(app: CatalogApp, editPorts = false) {
  if (app.app_id === 'easynettopo') return
  const host = selectedHost.value
  if (!host?.agent_id) {
    ElMessage.warning('请先选择并配对一台主机。')
    return
  }
  if (loadingConfig.value?.host.id === host.id && appKey(loadingConfig.value.app) === appKey(app)) return
  if (editPorts && !actionAllowed(app, 'configure_ports')) return
  const request = { host, app }
  loadingConfig.value = request
  try {
    const config = editPorts ? await getAppPortConfig(host.id, app) : await getAppConfig(app)
    if (loadingConfig.value !== request) return
    configState.value = { host, app, config, editPorts }
    configDialogOpen.value = true
  } catch (error) {
    if (loadingConfig.value === request) ElMessage.error('无法读取配置：' + errorMessage(error))
  } finally {
    if (loadingConfig.value === request) loadingConfig.value = null
  }
}

function actionAllowed(app: CatalogApp, action: AppAction) {
  const key = appKey(app)
  let row = data.statusByKey.value[key]
  if (row && recoveredUninstallCards.value.includes(selectedHostId.value + '|' + key) &&
    canRecoverFailedUninstall(row, dockerInventory.value, app.app_id)) {
    row = recoveredUninstallStatus(row)
  }
  const permissions = getAppPermissions(app, row, snapshot.value?.platform, !!selectedHost.value?.agent_id)
  return {
    install: permissions.canInstall,
    update: permissions.canUpdate,
    uninstall: permissions.canUninstall,
    adopt: permissions.canAdopt,
    force_update: permissions.canForceUpdate,
    configure_ports: !!row?.port_config_available && row.managed && row.allowed && !row.external && row.state === 'running' && row.result !== 'running' && app.app_id !== 'easynettopo'
  }[action]
}

function isCurrentTarget(host: Host) {
  const current = selectedHost.value
  return authenticated.value && current?.id === host.id && current.agent_id === host.agent_id && current.endpoint === host.endpoint
}

function handleAppAction(app: CatalogApp, action: AppAction) {
  const host = selectedHost.value
  if (!host || (action === 'install' && !app.native_install)) return
  return runAppAction(host, app, action)
}

async function runAppAction(
  host: Host,
  app: CatalogApp,
  action: AppAction,
  install?: { revision: string; config: Record<string, string> }
) {
  if (app.app_id === 'easynettopo' && action !== 'update') return
  if (!isCurrentTarget(host) || !host.agent_id || !actionAllowed(app, action)) return
  const key = appKey(app)
  const targetKey = host.id + '|' + key
  if (actionBusyKeys.has(targetKey)) return
  actionBusyKeys.add(targetKey)
  const contextVersion = hostContextVersion
  try {
    if (action === 'uninstall' || action === 'force_update') {
      const name = actionName(action)
      const details = action === 'uninstall'
        ? '默认保留持久化数据。'
        : 'Agent 将校验固定来源的应用包并执行更新，必要时修复旧脚本。更新可能重建容器，保留现有配置和持久化数据。'
      try {
        await ElMessageBox.confirm(
          '将在主机「' + host.name + '」（' + host.endpoint + '）上' + name + '「' + app.name + '」。' + details,
          '确认' + name,
          { type: 'warning', confirmButtonText: '确认' + name, cancelButtonText: '取消' }
        )
      } catch {
        return
      }
      if (contextVersion !== hostContextVersion || !actionAllowed(app, action)) return
    }
    setRecovered(host.id, key, false)
    const payload = (action === 'install' || action === 'configure_ports') && install
      ? { source_id: app.source_id, app_id: app.app_id, revision: install.revision, config: install.config }
      : action === 'install' || action === 'update' || action === 'adopt' || action === 'force_update'
        ? { source_id: app.source_id, app_id: app.app_id, revision: app.revision }
        : { source_id: app.source_id, app_id: app.app_id }
    const accepted = await executeAppAction(host.id, action, payload)
    if (!isCurrentTarget(host)) {
      ElMessage.info('主机「' + host.name + '」上的「' + app.name + '」请求已返回，请在该主机查看执行结果。')
      await data.tasksQuery.refetch()
      return
    }
    if (install && configState.value?.host.id === host.id && appKey(configState.value.app) === key) configDialogOpen.value = false
    if (action === 'update' && accepted.accepted) {
      ElMessage.info(app.name + ' 更新任务已加入队列，后台将自动执行。')
      await data.tasksQuery.refetch()
      return
    }
    if (action === 'uninstall' && accepted.result === 'failed') {
      const restored = await recoverFailedUninstall(host.id, app)
      ElMessage.warning(restored
        ? app.name + ' 卸载失败，但远端资源已不存在；已清理卡片旧任务并恢复待安装'
        : app.name + ' 卸载失败，远端资源仍存在或状态未确认；保留真实状态和失败信息')
      return
    }
    if (accepted.result === 'running') {
      pendingAction.value = { hostId: host.id, appKey: key, action, appName: app.name, errors: 0 }
      ElMessage.info(app.name + ' ' + actionName(action) + '请求已受理，正在等待 Agent 执行结果。')
    } else if (accepted.result === 'failed') {
      ElMessage.error(app.name + ' ' + actionName(action) + '失败：' + (accepted.message || '请检查目标主机状态'))
    } else if (accepted.result === 'succeeded') {
      ElMessage.success(app.name + ' ' + actionName(action) + '已完成。')
    } else {
      ElMessage.warning(app.name + ' 已受理，但最终结果尚未确认，请刷新状态核对。')
    }
    await data.statusQuery.refetch()
    if (accepted.result === 'succeeded' && !app.native_install) {
      await data.dockerQuery.refetch()
      const row = data.statusByKey.value[key]
      if (action === 'install' && contextVersion === hostContextVersion && isCurrentTarget(host) &&
        row?.install_result_available && row.managed && row.allowed && !row.external && row.state === 'running') {
        openInstallResult(host, app)
      }
    }
  } catch (error) {
    if (!isCurrentTarget(host)) {
      ElMessage.error('主机「' + host.name + '」上的「' + app.name + '」' + actionName(action) + '失败：' + errorMessage(error))
      return
    }
    const restored = action === 'uninstall' && await recoverFailedUninstall(host.id, app)
    if (restored) ElMessage.warning(app.name + ' 卸载指令失败，但远端已确认无应用资源；卡片已恢复待安装')
    else ElMessage.error(app.name + ' ' + actionName(action) + '失败：' + errorMessage(error) +
      (action === 'uninstall' ? '；资源仍存在或状态未确认，保留实际状态' : ''))
    if (action !== 'uninstall') await data.statusQuery.refetch()
  } finally {
    actionBusyKeys.delete(targetKey)
  }
}

async function submitInstallConfig(payload: { revision: string; config: Record<string, string> }) {
  const state = configState.value
  if (!configDialogOpen.value || !state || state.config.revision !== payload.revision) return
  await runAppAction(state.host, state.app, state.editPorts ? 'configure_ports' : 'install', payload)
}

function showAppInfo(app: CatalogApp) {
  const content = [
    '应用：' + app.name,
    '应用 ID：' + app.app_id,
    '来源：' + (sources.value.find(source => source.id === app.source_id)?.name || app.source_id),
    '版本：' + (app.revision || '本机保留记录'),
    '清单摘要：' + (app.manifest_sha256 || '无')
  ].join('\n')
  ElMessageBox.alert(content, '应用信息', { confirmButtonText: '关闭', type: 'info' })
}

async function submitLogin() {
  if (loginPending.value || !loginForm.username.trim() || !loginForm.password) return
  loginMutation.mutate()
}
async function clearNetworkNodeData() {
  if (dataClearBusy.value) return
  try {
    await ElMessageBox.confirm(
      '将删除 EasyNetTopo 本地保存的全部网络节点属性，包括节点别名、公网 IP 标记及地址、地理位置和经纬度。不会删除实时 EasyTier 节点、设备记录、主机或 Agent 配对。此操作不可恢复，是否继续？',
      '确认清除节点数据',
      { type: 'warning', confirmButtonText: '确认清除', cancelButtonText: '取消' }
    )
  } catch { return }

  dataClearBusy.value = 'nodes'
  try {
    await clearNodeAttributes()
    await queryClient.invalidateQueries({ queryKey: ['network-node-attributes'] })
    dataManagementDialogOpen.value = false
    ElMessage.success('EasyNetTopo 网络节点数据已清除。')
  } catch (error) {
    ElMessage.error('清除网络节点数据失败：' + errorMessage(error))
  } finally {
    dataClearBusy.value = ''
  }
}

async function clearAllDeviceData() {
  if (dataClearBusy.value) return
  try {
    await ElMessageBox.confirm(
      '将删除 EasyNetTopo 本地全部设备记录，包括网络节点基础设备、普通设备、历史设备、设备服务、设备分组、网关组、OpenWrt RPCD 配置和节点同步记录，并关闭节点自动补充。不会删除网络节点属性、主机登记、Agent 配对或远端资源。此操作不可恢复，是否继续？',
      '确认清除设备数据',
      { type: 'warning', confirmButtonText: '确认清除全部设备', cancelButtonText: '取消' }
    )
  } catch { return }

  dataClearBusy.value = 'devices'
  try {
    await clearDeviceDataApi()
    queryClient.setQueryData(['device-network-node-sync'], { enabled: false })
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['devices'] }),
      queryClient.invalidateQueries({ queryKey: ['device-node-devices'] }),
      queryClient.invalidateQueries({ queryKey: ['device-network-node-sync'] }),
      queryClient.invalidateQueries({ queryKey: ['device-groups'] }),
      queryClient.invalidateQueries({ queryKey: ['gateway-groups'] }),
      queryClient.invalidateQueries({ queryKey: navigationServicesKey })
    ])
    dataManagementDialogOpen.value = false
    ElMessage.success('EasyNetTopo 设备数据已全部清除；需要时可重新初始化网络节点。')
  } catch (error) {
    await queryClient.invalidateQueries({ queryKey: ['device-network-node-sync'] })
    ElMessage.error('清除设备数据失败：' + errorMessage(error))
  } finally {
    dataClearBusy.value = ''
  }
}

function handleWorkbenchCommand(command: string) {
  if (command === 'data') dataManagementDialogOpen.value = true
  if (command === 'logout') void logout()
}

async function logout() {
  try {
    await logoutApi()
    appQueryClient.clear()
    ui.selectHost('')
    await authQuery.refetch()
    ElMessage.success('已退出登录。')
  } catch (error) {
    ElMessage.error('退出登录失败：' + errorMessage(error))
  }
}
</script>

<template>
  <main v-if="authLoading" class="auth-screen">
    <section class="auth-card">
      <div class="auth-brand">EasyNetTopo</div>
      <el-skeleton :rows="3" animated />
      <p>正在连接控制端…</p>
    </section>
  </main>

  <main v-else-if="authError" class="auth-screen">
    <section class="auth-card">
      <div class="auth-brand">EasyNetTopo</div>
      <el-result icon="error" title="控制端暂时不可用" :sub-title="authError">
        <template #extra>
          <el-button type="primary" @click="authQuery.refetch()">重试连接</el-button>
        </template>
      </el-result>
    </section>
  </main>

  <main v-else-if="!initialized" class="auth-screen">
    <section class="auth-card">
      <div class="auth-brand">EasyNetTopo</div>
      <el-result icon="info" title="首次初始化" sub-title="请先在服务器可信终端运行 easynettopo admin init。">
        <template #extra>
          <el-button type="primary" @click="authQuery.refetch()">刷新状态</el-button>
        </template>
      </el-result>
    </section>
  </main>

  <main v-else-if="!authenticated" class="auth-screen">
    <section class="auth-card login-card">
      <div class="auth-brand">EasyNetTopo</div>
      <p class="auth-kicker">易网拓扑</p>
      <h1>管理员登录</h1>
      <p class="auth-description">登录后管理已配对主机与 Docker 应用。</p>
      <el-form label-position="top" @submit.prevent="submitLogin">
        <el-form-item label="账号">
          <el-input v-model="loginForm.username" autocomplete="username" />
        </el-form-item>
        <el-form-item label="密码">
          <el-input v-model="loginForm.password" type="password" show-password autocomplete="current-password" />
        </el-form-item>
        <el-button class="login-button" type="primary" native-type="submit" :loading="loginPending" :disabled="loginPending || !loginForm.username.trim() || !loginForm.password">
          登录控制端
        </el-button>
      </el-form>
    </section>
  </main>

  <div v-else class="ent-shell" :class="{ 'is-collapsed': ui.sidebarCollapsed }">
    <SidebarNav :collapsed="ui.sidebarCollapsed" @toggle="ui.toggleSidebar()" />
    <main class="workspace">
      <header class="topbar">
        <div>
          <div class="crumb">EasyNetTopo <span>/</span> 工作台</div>
          <div class="page-title"><span class="title-square"></span><h1>{{ pageTitle }}</h1></div>
        </div>
        <div class="topbar-actions">
          <el-select class="theme-switcher" aria-label="页面主题" :model-value="ui.themeMode"
            size="small" @update:model-value="changeThemeMode">
            <el-option label="跟随系统" value="system" />
            <el-option label="浅色模式" value="light" />
            <el-option label="深色模式" value="dark" />
          </el-select>
          <el-dropdown trigger="click" placement="bottom-end" @command="handleWorkbenchCommand">
            <el-button class="workbench-menu" aria-label="工作台管理菜单">
              管理<el-icon><ArrowDown /></el-icon>
            </el-button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item v-if="controllerId" disabled>控制端 {{ controllerId.slice(0, 8) }}</el-dropdown-item>
                <el-dropdown-item command="data" :icon="Delete" :disabled="!!dataClearBusy">数据管理</el-dropdown-item>
                <el-dropdown-item command="logout" :icon="SwitchButton" divided>退出登录</el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
        </div>
      </header>

      <ServiceNavigationPane v-if="isNavigationPage" :hosts="hosts" />
      <NetworkNodesPane v-else-if="isNetworkPage" :hosts="hosts" :hosts-loading="data.hostsQuery.isPending.value" :hosts-error="data.hostsQuery.error.value ? errorMessage(data.hostsQuery.error.value) : ''" />
      <DevicesPane v-else-if="isDevicesPage" :hosts="hosts" />
      <NetworkMapPane v-else-if="isMapPage" :hosts="hosts" :hosts-loading="data.hostsQuery.isPending.value" :hosts-error="data.hostsQuery.error.value ? errorMessage(data.hostsQuery.error.value) : ''" />
      <div v-else class="main-layout">
        <HostListPane
          :hosts="hosts"
          :tasks="executionTasks"
          :selected-host-id="selectedHostId"
          :selected-health-status="healthStatus"
          :refreshing="refreshing"
          @select="ui.selectHost"
          @add="addHostOpen = true"
          @refresh="refreshAll"
          @edit="openEditor"
          @docker="openDocker"
          @delete="removeHost"
          @network="toggleNetworkEntry"
        />
        <StorePane
          :host="selectedHost"
          :tasks="executionTasks"
          :recovered-uninstall-cards="recoveredUninstallCards"
          :snapshot="snapshot"
          :docker-inventory="dockerInventory"
          :snapshot-loading="snapshotLoading"
          :snapshot-error="snapshotError"
          :apps="visibleApps"
          :sources="sources"
          :rows="rows"
          :loading="marketLoading"
          :status-error="statusError"
          :filter="ui.appFilter"
          :busy-keys="actionBusyKeys"
          :loading-config-key="loadingConfig ? appKey(loadingConfig.app) : ''"
          :pending-key="pendingKey"
          :agent-maintenance="agentMaintenanceForHost"
          :agent-update-busy="agentUpdateBusy"
          :agent-can-update="agentCanUpdate"
          :agent-can-force-update="agentCanForceUpdate"
          @settings="sourceSettingsOpen = true"
          @agent-update="requestAgentUpdate"
          @filter-change="ui.appFilter = $event"
          @configure="openInstallConfig"
          @edit-ports="app => openInstallConfig(app, true)"
          @action="handleAppAction"
          @info="showAppInfo"
          @install-result="handleInstallResult"
          @resolve-task="resolveTask"
        />
      </div>
    </main>

    <AddHostDialog v-model="addHostOpen" :saving="addHostSaving" @submit="submitNewHost" />
    <HostEditorDialog
      v-model="editorOpen"
      :host="editorHost"
      :saving="editorSaving"
      :pairing="pairing"
      @save="saveHost"
      @pair="pairHost"
    />
    <SourceSettingsDialog
      v-model="sourceSettingsOpen"
      :sources="sources"
      :saving="sourceSaving"
      :busy-source-id="busySourceId"
      :deleting-source-id="deletingSourceId"
      @create="addSource"
      @refresh="syncSource"
      @delete="removeSource"
    />
    <DockerResourceDrawer
      v-model="dockerOpen"
      :host="selectedHost"
      :inventory="dockerInventory"
      :loading="dockerLoading"
      :error="dockerError"
    />
    <AppConfigDialog
      v-model="configDialogOpen"
      :host="configState?.host || null"
      :app="configApp"
      :revision="configRevision"
      :fields="configFields"
      :edit-ports="configState?.editPorts"
      :saving="!!configState && actionBusyKeys.has(configState.host.id + '|' + appKey(configState.app))"
      @submit="submitInstallConfig"
    />
    <el-dialog v-model="installResultOpen" title="应用初始化信息" width="min(520px, calc(100vw - 28px))" :close-on-click-modal="false" destroy-on-close>
      <p v-if="installResultTarget">{{ installResultTarget.app.name }} · {{ installResultTarget.host.name }}</p>
      <p v-if="installResultLoading" role="status">正在获取当前初始化信息…</p>
      <el-alert v-else-if="installResultError" :title="installResultError" type="warning" :closable="false" show-icon />
      <template v-else-if="installResultData">
        <el-alert v-if="installResultData.auth.state === 'initialized'" title="认证初始化已完成" type="success" :closable="false" show-icon />
        <template v-else>
          <el-alert title="请使用初始化令牌创建登录账号。令牌可能在容器重启后变化。" type="info" :closable="false" show-icon />
          <p>Setup Token</p>
          <el-input :model-value="installResultData.auth.setup_token || ''" :type="installTokenVisible ? 'text' : 'password'" readonly aria-label="Setup Token" />
          <div style="margin-top: 8px; display: flex; gap: 8px; flex-wrap: wrap">
            <el-button size="small" @click="installTokenVisible = !installTokenVisible">{{ installTokenVisible ? '隐藏' : '显示' }}</el-button>
            <el-button size="small" @click="copyInstallToken">复制令牌</el-button>
          </div>
        </template>
        <p>访问地址：<a :href="installResultData.access_url" target="_blank" rel="noopener noreferrer">{{ installResultData.access_url }}</a></p>
        <p v-if="installResultData.auth.state === 'pending_setup' && installResultData.setup_url">
          <a :href="installResultData.setup_url" target="_blank" rel="noopener noreferrer">前往初始化认证</a>
        </p>
        <p>请通过可信网络访问，避免在不可信 HTTP 链路传输登录信息。</p>
      </template>
      <template #footer>
        <el-button :disabled="installResultLoading" @click="refreshInstallResult">刷新</el-button>
        <el-button type="primary" @click="installResultOpen = false">关闭</el-button>
      </template>
    </el-dialog>
    <el-dialog
      v-model="dataManagementDialogOpen"
      title="数据管理"
      width="min(560px, calc(100vw - 28px))"
      :close-on-click-modal="!dataClearBusy"
      :close-on-press-escape="!dataClearBusy"
    >
      <div class="data-management-dialog">
        <el-alert
          title="这里只清除 EasyNetTopo 本地保存的数据，不会操作远程 EasyTier、Agent 或主机资源。删除后不可恢复。"
          type="warning"
          :closable="false"
          show-icon
        />
        <section class="data-clear-item">
          <div class="data-clear-copy">
            <h3>清除节点数据</h3>
            <p>仅清除 EasyNetTopo 网络节点属性：节点别名、公网 IP 标记及地址、国家地区、经纬度位置。</p>
            <span>保留设备记录、主机登记、Agent 配对及实时网络节点。</span>
          </div>
          <el-button
            type="danger"
            plain
            :loading="dataClearBusy === 'nodes'"
            :disabled="!!dataClearBusy"
            @click="clearNetworkNodeData"
          >清除节点数据</el-button>
        </section>
        <el-divider />
        <section class="data-clear-item">
          <div class="data-clear-copy">
            <h3>清除设备数据</h3>
            <p>清除节点基础设备、普通及历史设备、设备服务、设备分组、网关组、OpenWrt RPCD 配置和节点同步记录。</p>
            <span>同时关闭节点自动补充；网络节点属性、主机和 Agent 配对保持不变。</span>
          </div>
          <el-button
            type="danger"
            plain
            :loading="dataClearBusy === 'devices'"
            :disabled="!!dataClearBusy"
            @click="clearAllDeviceData"
          >清除设备数据</el-button>
        </section>
      </div>
      <template #footer>
        <el-button :disabled="!!dataClearBusy" @click="dataManagementDialogOpen = false">关闭</el-button>
      </template>
    </el-dialog>
  </div>

  <dialog
    v-if="authenticated && selfUpdatePending"
    ref="selfUpdateDialog"
    class="self-update-mask"
    aria-labelledby="self-update-title"
    aria-describedby="self-update-instructions"
    @pointermove="handleSelfUpdatePointerMove"
    @cancel.prevent
  >
    <section class="self-update-message">
      <el-icon aria-hidden="true"><CircleCheck /></el-icon>
      <h2 id="self-update-title">EasyNetTopo 更新成功</h2>
      <p id="self-update-instructions">移动鼠标或点击下方按钮，即可刷新页面。</p>
      <el-button type="primary" @click="refreshAfterSelfUpdate">立即刷新</el-button>
    </section>
  </dialog>
</template>

<style scoped>
.self-update-mask {
  position: fixed;
  inset: 0;
  width: 100%;
  height: 100%;
  max-width: none;
  max-height: none;
  margin: 0;
  padding: 20px;
  border: 0;
  background: var(--ent-panel);
  color: var(--ent-text);
}
.self-update-mask[open] { display: grid; place-items: center; }
.self-update-mask::backdrop { background: var(--ent-panel); }
.self-update-message {
  width: min(440px, 100%);
  padding: clamp(22px, 6vw, 40px);
  border: 1px solid var(--ent-line);
  border-radius: 16px;
  background: var(--ent-panel-2);
  text-align: center;
}
.self-update-message > .el-icon { color: var(--el-color-success); font-size: 44px; }
.self-update-message h2 { margin: 16px 0 10px; font-size: clamp(20px, 5vw, 26px); }
.self-update-message p { margin: 0 0 22px; color: var(--ent-muted); }

.auth-screen {
  display: grid;
  width: 100%;
  min-height: 100%;
  place-items: center;
  padding: 24px;
  background:
    radial-gradient(ellipse at 75% 5%, #14325366, transparent 42%),
    linear-gradient(180deg, #0b1726, #07111f 75%);
}
.auth-card {
  width: min(430px, 100%);
  padding: 30px;
  border: 1px solid #29445c;
  border-radius: 18px;
  background: linear-gradient(145deg, #102136, #0d1c2e);
  box-shadow: 0 22px 60px #0005;
}
.auth-brand {
  background: linear-gradient(100deg, #f5faff 30%, #88dff4);
  background-clip: text;
  color: transparent;
  font-size: 25px;
  font-weight: 780;
  letter-spacing: -.8px;
}
.auth-card > p { color: var(--ent-muted); font-size: 12px; }
.auth-kicker { margin: 6px 0 24px; color: #718daa !important; font-size: 9px !important; letter-spacing: 1.8px; }
.login-card h1 { margin: 0; font-size: 22px; }
.auth-description { margin: 8px 0 22px; }
.login-button { width: 100%; margin-top: 8px; }
.ent-shell {
  display: grid;
  width: 100%;
  height: 100dvh;
  grid-template-columns: var(--ent-sidebar-width) minmax(0, 1fr);
  transition: grid-template-columns .25s ease;
}
.ent-shell.is-collapsed { grid-template-columns: var(--ent-sidebar-collapsed-width) minmax(0, 1fr); }
.workspace {
  position: relative;
  display: flex;
  min-width: 0;
  min-height: 0;
  flex-direction: column;
  overflow: hidden;
  background: var(--ent-workspace-gradient);
}
.workspace::before {
  position: absolute;
  pointer-events: none;
  inset: 0;
  opacity: .2;
  background-image: linear-gradient(var(--ent-grid-line) 1px, transparent 1px), linear-gradient(90deg, var(--ent-grid-line) 1px, transparent 1px);
  background-size: 36px 36px;
  mask-image: linear-gradient(to bottom, #000, transparent 68%);
  content: '';
}
.workspace > * { position: relative; z-index: 1; }
.topbar {
  display: flex;
  min-height: 79px;
  align-items: center;
  justify-content: space-between;
  gap: 20px;
  padding: 0 27px;
  border-bottom: 1px solid #24384c;
  background: var(--ent-topbar-bg);
  backdrop-filter: blur(14px);
}
.crumb { display: flex; align-items: center; gap: 10px; color: #7f9eba; font-size: 12px; letter-spacing: .2px; }
.crumb span { opacity: .45; }
.page-title { display: flex; align-items: center; gap: 12px; margin-top: 5px; }
.title-square { width: 3px; height: 24px; border-radius: 10px; background: var(--ent-cyan); box-shadow: 0 0 12px #49e6eacc; }
.page-title h1 { margin: 0; font-size: 22px; font-weight: 750; letter-spacing: .4px; }
.topbar-actions { display: flex; align-items: center; gap: 10px; }
.theme-switcher { width: 120px; flex: none; }
.workbench-menu .el-icon { margin-left: 6px; }
.topbar-actions :deep(.el-button) { color: #9ab6cf; }
.data-management-dialog { display: flex; flex-direction: column; gap: 16px; }
.data-clear-item { display: flex; align-items: center; justify-content: space-between; gap: 18px; }
.data-clear-copy { min-width: 0; }
.data-clear-copy h3 { margin: 0 0 7px; font-size: 14px; font-weight: 700; }
.data-clear-copy p { margin: 0 0 6px; color: var(--el-text-color-regular); font-size: 13px; line-height: 1.65; }
.data-clear-copy span { color: var(--ent-dim); font-size: 11px; line-height: 1.5; }
@media (max-width: 560px) {
  .data-clear-item { align-items: stretch; flex-direction: column; }
  .data-clear-item :deep(.el-button) { align-self: flex-start; }
}
.main-layout { display: grid; min-height: 0; flex: 1; grid-template-columns: var(--ent-host-pane-width) minmax(0, 1fr); }
@media (max-width: 1460px) { .main-layout { grid-template-columns: 286px minmax(0, 1fr); } }
@media (max-width: 1110px) { .main-layout { grid-template-columns: 250px minmax(0, 1fr); } }
@media (max-width: 1000px) {
  .ent-shell, .ent-shell.is-collapsed { grid-template-columns: 70px minmax(0, 1fr); }
  .topbar { min-height: 70px; padding: 0 18px; }
  .page-title h1 { font-size: 19px; }
  .main-layout { grid-template-columns: 220px minmax(0, 1fr); }
}
@media (max-width: 760px) {
  .ent-shell, .ent-shell.is-collapsed { grid-template-columns: minmax(0, 1fr); grid-template-rows: minmax(0, 1fr) auto; }
  .workspace { grid-row: 1; }
  .main-layout { grid-template-columns: 1fr; grid-template-rows: auto minmax(0, 1fr); }
  .topbar { min-height: 54px; gap: 8px; padding: 0 12px; }
  .crumb { display: none; }
  .page-title h1 { font-size: 17px; }
  .topbar-actions { gap: 6px; }
  .theme-switcher { width: 100px; }
  .page-title { margin-top: 0; gap: 8px; }
  .auth-screen { padding: 14px; }
  .auth-card { padding: 22px; }
}
</style>
