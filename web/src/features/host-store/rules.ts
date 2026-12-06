import type { AppPermissions, AppRef, AppStatus, CatalogApp, DockerInventory } from './types'

export const appKey = (app: AppRef) => app.source_id + '/' + app.app_id

type StoreCard = { key: string; name: string; sortOrder?: number; app?: CatalogApp }
const appNames = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'base' })

export function orderedStoreCards(apps: CatalogApp[]): StoreCard[] {
  const agent: StoreCard = { key: 'native-agent', name: 'EasyHostAgent' }
  const cards = [agent]
  for (const app of apps) {
    if (app.catalog_only && app.app_id === 'easyhostagent') {
      // 多个源声明同一张原生卡片时，采用最小的已配置排序值。
      if (app.sort_order != null && (agent.sortOrder == null || app.sort_order < agent.sortOrder)) {
        agent.sortOrder = app.sort_order
      }
    } else {
      cards.push({ key: appKey(app), name: app.name, sortOrder: app.sort_order, app })
    }
  }
  return cards.sort((a, b) => (a.sortOrder ?? Infinity) - (b.sortOrder ?? Infinity) ||
    appNames.compare(a.name, b.name) || a.key.localeCompare(b.key))
}

// 旧版 Agent 会返回同名 Compose 状态。原生应用必须使用与安装方式匹配的探测结果。
export function normalizeNativeStatus(row: AppStatus, nativeKeys: Set<string>): AppStatus {
  if (!nativeKeys.has(appKey(row)) || row.mode === 'macos_homebrew') return row
  return {
    source_id: row.source_id, app_id: row.app_id, state: 'unknown',
    managed: false, allowed: false, blocked_reason: 'native_install_unsupported'
  }
}

export function isInstalledStatus(row: AppStatus): boolean {
  if (row.mode === 'macos_homebrew') return row.state === 'installed'
  return row.managed || !!row.external
}

export function getAppPermissions(app: CatalogApp, row?: AppStatus, platform = '', paired = true): AppPermissions {
  if (app.native_install === 'macos_homebrew') {
    const supported = paired && platform === 'macos' && row?.mode === app.native_install
    const installed = supported && row.state === 'installed'
    const installing = supported && row.result === 'running'
    let reason = ''
    if (!paired) reason = '请先配对目标 Mac 上的 EasyHostAgent。'
    else if (platform && platform !== 'macos') reason = '此应用需要安装在 macOS 主机上。'
    else if (!row || !platform) reason = '等待已配对的 Mac 回报安装状态。'
    else if (!supported) reason = '请先更新目标 Mac 上的 EasyHostAgent，以支持 Homebrew 原生安装。'
    else if (!installed && !installing && (!row.allowed || row.state !== 'not_installed')) {
      reason = row.message || '目标 Mac 尚未就绪，请核对 Homebrew 和 Agent 的安装状态。'
    }
    return {
      showInstall: !installed || installing,
      canInstall: supported && row.allowed && row.state === 'not_installed' && !installing && !!app.revision,
      showUpdate: false, canUpdate: false, showUninstall: false, canUninstall: false,
      showAdopt: false, canAdopt: false, showForceUpdate: false, canForceUpdate: false,
      grantRequired: false, blockReason: reason
    }
  }
  const managed = !!row?.managed
  const external = !!row?.external
  const showAdopt = false // 原有 Deploy 应用完成身份核验后自动关联
  // 安装任务已受理但容器尚未创建时，不能把中间态显示成“容器缺失/重新安装”。
  const installing = row?.action === 'install' && row.result === 'running'
  const showInstall = installing || !row || (!managed && !external) || row.state === 'missing'
  const showUpdate = (managed || external) && !!app.revision
  const showUninstall = managed || external
  const canInstall = !installing && !!row?.allowed && !external && row.state !== 'unknown' &&
    (!managed || row.state === 'missing' ||
      (row.action === 'install' && ['failed', 'unknown'].includes(row.result || '') &&
        row.state === 'not_installed'))
  const canUpdate = !!row?.allowed && managed && !external && !!app.revision &&
    ['running', 'stopped', 'partial'].includes(row.state)
  const canUninstall = !!row?.allowed && managed && !external && row.state !== 'unknown'
  const canAdopt = false
  const canForceUpdate = (platform === 'linux' || platform === 'fnos') && !!app.revision &&
    !!row?.force_updatable && (managed && !!row.allowed && !external ||
      external && row.blocked_reason === 'legacy_scripts_missing')
  const grantRequired = false

  let blockReason = ''
  if (!row) blockReason = '正在获取目标主机的应用状态。'
  else if (row.blocked_reason === 'grant_required') blockReason = '目标主机 Agent 版本过旧，请先更新 Agent。'
  else if (row.blocked_reason === 'source_conflict') blockReason = '此应用已有其他 Git 来源的安装记录，不能用当前来源覆盖。'
  else if (row.blocked_reason === 'adoption_required') blockReason = '检测到原 Deploy 部署，正在自动核验并关联。关联完成后可直接更新、强制更新或卸载。'
  else if (row.blocked_reason === 'legacy_scripts_missing') blockReason = '已核实原 Deploy 项目归属，但原始脚本缺失或不安全。可确认强制更新，从经过校验的 Git 应用包补齐标准脚本，保留原数据与配置。'
  else if (row.blocked_reason === 'legacy_project_name') blockReason = '已识别旧版 OpenCode 正在运行，但其 Compose 项目名为 deploy。为避免新旧容器冲突，仅关联运行状态；需先从目标主机安全迁移项目名后才能接管。'
  else if (row.blocked_reason === 'legacy_identity_mismatch') blockReason = '该项目的 Compose 工作目录与接管记录不一致，已禁用管理操作。'
  else if (external || row.blocked_reason === 'external_project') blockReason = '同名项目不属于受支持的 Deploy 目录，无法安全接管或卸载。'
  else if (!row.allowed) blockReason = '应用身份或来源校验未通过，禁止执行远程操作。'
  else if (row.state === 'unknown') blockReason = '无法确认 Docker 状态，暂时禁止安装、更新或卸载。'
  else if (row.state === 'missing') blockReason = '已有受管安装记录，但服务容器缺失；可以重新安装。'

  if (app.catalog_only) {
    // 已存在的受管记录仍可通过 Agent 卸载，目录条目本身不提供部署包。
    const showRetainedUninstall = managed && app.app_id !== 'easynettopo'
    return {
      showInstall: false, canInstall: false, showUpdate: false, canUpdate: false,
      showUninstall: showRetainedUninstall, canUninstall: showRetainedUninstall && canUninstall,
      showAdopt: false, canAdopt: false, showForceUpdate: false, canForceUpdate: false,
      grantRequired: false, blockReason: showRetainedUninstall && !canUninstall ? blockReason : ''
    }
  }

  // EasyNetTopo 是控制台本身：应用商店仅允许更新已安装的受管实例。
  // 不展示安装、卸载、强制更新入口，也不自动赋予外部容器更新权限。
  if (app.app_id === 'easynettopo') {
    // macOS 经 Agent 校验部署身份后复用已有 deploy macOS 更新入口。
    const supported = platform === 'linux' || platform === 'fnos' || platform === 'macos'
    return {
      showInstall: false, canInstall: false,
      showUpdate: !!app.revision, canUpdate: supported && canUpdate,
      showUninstall: false, canUninstall: false,
      showAdopt: false, canAdopt: false,
      showForceUpdate: false, canForceUpdate: false,
      grantRequired: false,
      blockReason: !supported && platform
        ? 'EasyNetTopo 当前主机平台不受支持，请通过 deploy 更新。'
        : blockReason || (!managed ? 'EasyNetTopo 只支持更新已有受管安装，不提供安装或卸载。' : '')
    }
  }

  return {
    showInstall, canInstall, showUpdate, canUpdate, showUninstall, canUninstall,
    showAdopt, canAdopt, showForceUpdate: canForceUpdate,
    canForceUpdate, grantRequired, blockReason
  }
}


// 卸载脚本失败不代表资源已删除；必须由完整的 Docker 清单验证无受管容器。
export function canRecoverFailedUninstall(
  status: AppStatus | undefined, inventory: DockerInventory | undefined, appId: string
): boolean {
  if (!status || status.external || (status.state !== 'not_installed' && status.state !== 'missing')) return false
  if (!inventory?.complete) return false
  return !inventory.resources.some(resource =>
    resource.kind === 'compose_project' &&
    (resource.compose_project === appId || resource.name === appId))
}

export function recoveredUninstallStatus(status: AppStatus): AppStatus {
  return {
    ...status, managed: false, external: false, state: 'not_installed',
    action: undefined, result: undefined, message: undefined, blocked_reason: undefined
  }
}
