import type { ExecutionTask } from './types'

const inProgress = (task: ExecutionTask) =>
  task.state === 'running' || task.state === 'preparing'
const pending = (task: ExecutionTask) => task.state === 'queued'

// 任务接口按创建顺序倒排，完成时间较晚的旧任务也不能覆盖新任务。
export function latestHostTask(tasks: ExecutionTask[], hostId: string): ExecutionTask | undefined {
  return tasks.find(task => task.host_id === hostId && task.type === 'host')
}

function matchesAppTask(task: ExecutionTask, hostId: string, sourceId: string, appId: string): boolean {
  return task.type === 'application' && task.host_id === hostId &&
    task.source_id === sourceId && task.app_id === appId
}

export function latestAppTask(
  tasks: ExecutionTask[], hostId: string, sourceId: string, appId: string
): ExecutionTask | undefined {
  return tasks.find(task => matchesAppTask(task, hostId, sourceId, appId))
}

export function blockingAppTask(
  tasks: ExecutionTask[], hostId: string, sourceId: string, appId: string
): ExecutionTask | undefined {
  return tasks.find(task => task.state === 'interrupted' && matchesAppTask(task, hostId, sourceId, appId))
}

export function currentAppTask(
  tasks: ExecutionTask[], hostId: string, sourceId: string, appId: string
): ExecutionTask | undefined {
  const appTasks = tasks.filter(task => matchesAppTask(task, hostId, sourceId, appId))
  return appTasks.find(inProgress) || appTasks.find(task => task.state === 'interrupted') || appTasks.find(pending) || appTasks[0]
}

export function taskStateLabel(state: ExecutionTask['state']): string {
  return ({
    queued: '排队中',
    preparing: '准备中',
    running: '执行中',
    succeeded: '完成',
    failed: '执行失败',
    interrupted: '任务中断',
    cancelled: '已被新任务替代'
  } as Record<ExecutionTask['state'], string>)[state]
}

export function taskSourceLabel(source: string): string {
  return ({
    github_actions: 'GitHub Actions',
    manual: '手动更新',
    api: '接口触发'
  } as Record<string, string>)[source] || source
}

export function taskActive(task?: ExecutionTask): boolean {
  return !!task && (inProgress(task) || pending(task))
}

export function formatTaskTime(task: ExecutionTask): string {
  return new Date(task.finished_at || task.started_at || task.created_at).toLocaleString()
}

export function formatTaskDetails(task: ExecutionTask): string {
  const message = task.message?.startsWith('agent-baseline:') ? undefined : task.message
  return [taskStateLabel(task.state), taskSourceLabel(task.trigger_source), task.id,
    '触发于 ' + formatTaskTriggerTime(task), message]
    .filter(Boolean).join(' · ')
}

// 任务触发时间恒取创建时间，不能使用开始/完成时间替代。
export function formatTaskTriggerTime(task: ExecutionTask): string {
  const time = new Date(task.created_at)
  return Number.isNaN(time.getTime()) ? '未知' : time.toLocaleString()
}

// 首次响应只记录历史任务，后续跨主机的新成功更新只通知页面一次。
export function createSelfUpdateDetector() {
  let initialized = false
  let triggered = false
  const completed = new Set<string>()
  return (tasks: ExecutionTask[]): boolean => {
    let changed = false
    for (const task of tasks) {
      if (task.type !== 'application' || task.app_id !== 'easynettopo' ||
          task.action !== 'update' || task.state !== 'succeeded') continue
      if (!completed.has(task.id)) changed = true
      completed.add(task.id)
    }
    const shouldNotify = initialized && changed && !triggered
    initialized = true
    if (shouldNotify) triggered = true
    return shouldNotify
  }
}
