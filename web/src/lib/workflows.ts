// Workflows: steps in order. Types and calls for /api/v1/workflows; mirrors internal/workflows.

import { api, type AlertKind } from './api'
import { t } from './i18n.svelte'
import { list } from './reply'

export type StepKind = 'power' | 'snapshot' | 'backup' | 'command' | 'until' | 'wait' | 'call' | 'tell' | 'ask'
export interface Step {
  kind: StepKind
  machines?: string[]
  action?: 'start' | 'shutdown' | 'reboot' | 'force-off'
  keep?: number
  script?: string
  check?: 'agent' | 'off' | 'port'
  port?: number
  url?: string
  text?: string
  seconds?: number
  goOn?: boolean
}
export interface When { kind: 'manual' | 'time' | 'alert' | 'call'; every?: 'hours' | 'daily' | 'weekly'; hours?: number; at?: string; weekday?: number; alerts?: AlertKind[]; machines?: string[] }
export interface Workflow { id: string; name: string; enabled: boolean; when: When; steps: Step[]; onFailure: Step[] }
export type RunState = 'running' | 'waiting' | 'done' | 'failed' | 'stopped' | 'skipped'
export interface Result { step: Step; onFailure?: boolean; state?: RunState; started?: string; finished?: string; output?: string }
export interface Run { id: string; workflow: string; by: string; started: string; finished?: string; state: RunState; steps: Result[] }
export interface WorkflowView extends Workflow { hasSecret: boolean; next?: string; runs: Run[] }

const path = (id: string, rest = '') => `/api/v1/workflows/${encodeURIComponent(id)}${rest}`
const runPath = (id: string, rest: string) => `/api/v1/workflow-runs/${encodeURIComponent(id)}${rest}`

export const workflows = {
  async all(): Promise<WorkflowView[]> {
    const r = await api.get<{ workflows?: WorkflowView[] }>('/api/v1/workflows')
    return list(r.workflows).map((w) => ({ ...w, steps: list(w.steps), onFailure: list(w.onFailure), runs: list(w.runs).map((x) => ({ ...x, steps: list(x.steps) })) }))
  },
  save: ({ id, name, enabled, when, steps, onFailure }: Workflow) => {
    const body = { name, enabled, when, steps, onFailure }
    return id ? api.put<Workflow>(path(id), body) : api.post<Workflow>('/api/v1/workflows', body)
  },
  remove: (id: string) => api.delete(path(id)),
  run: (id: string) => api.post<Run>(path(id, '/run')),
  secret: (id: string) => api.post<{ secret: string; path: string }>(path(id, '/secret')),
  stop: (run: string) => api.post(runPath(run, '/stop')),
  answer: (run: string, goOn: boolean) => api.post(runPath(run, '/answer'), { goOn }),
}

export const TRIGGER = 'trigger'
export const needsMachine = (k: StepKind) => ['power', 'snapshot', 'backup', 'command', 'until'].includes(k)
export const STEP_NAMES: Record<StepKind, string> = {
  power: t('Switch a machine on or off'), snapshot: t('Take a snapshot'), backup: t('Back up'), command: t('Run a command in a machine'), until: t('Wait until something is ready'),
  wait: t('Wait some time'), call: t('Call another system'), tell: t('Send a message'), ask: t('Ask a person'),
}
export const ACTION_NAMES: Record<NonNullable<Step['action']>, string> = { start: t('Start'), shutdown: t('Shut down and wait until it is off'), reboot: t('Restart'), 'force-off': t('Cut the power') }
export const CHECK_NAMES: Record<NonNullable<Step['check']>, string> = { agent: t('the system answers'), off: t('it is off'), port: t('a port answers') }

/** A new step with the values the daemon would take. */
export function newStep(kind: StepKind): Step {
  const s: Step = { kind, goOn: false }
  if (needsMachine(kind)) s.machines = []
  const seconds: Partial<Record<StepKind, number>> = { power: 180, snapshot: 600, backup: 21600, command: 600, until: 300, wait: 30, call: 30, ask: 86400 }
  if (seconds[kind]) s.seconds = seconds[kind]
  if (kind === 'power') s.action = 'start'
  if (kind === 'snapshot') s.keep = 3
  if (kind === 'until') s.check = 'agent'
  if (kind === 'command') s.script = ''
  if (kind === 'call') s.url = ''
  if (kind === 'tell' || kind === 'ask') s.text = ''
  return s
}

export function stepText(s: Step, name: (uuid: string) => string): string {
  const who = (s.machines ?? []).map((m) => (m === TRIGGER ? t("the alert's machine") : name(m))).join(', ')
  switch (s.kind) {
    case 'power': return `${ACTION_NAMES[s.action ?? 'start']}: ${who}`
    case 'snapshot': return t('Snapshot of {who}', { who })
    case 'backup': return t('Backup of {who}', { who })
    case 'command': return t('Command in {who}: {line}', { who, line: (s.script ?? '').trim().split('\n')[0].slice(0, 80) })
    case 'until': return t('Wait until {what}: {who}', { what: s.check === 'port' ? t('port {n} answers', { n: s.port ?? 0 }) : CHECK_NAMES[s.check ?? 'agent'], who })
    case 'wait': return t('Wait {n} seconds', { n: s.seconds ?? 0 })
    case 'call': return t('Call {where}', { where: (s.url ?? '').replace(/^(https?:\/\/[^/?#]+).*$/i, '$1') })
    case 'tell': return t('Message: {text}', { text: s.text ?? '' })
    case 'ask': return t('Ask: {text}', { text: s.text ?? '' })
  }
}

function stepProblem(s: Step): string {
  if (needsMachine(s.kind) && !s.machines?.length) return t('choose a machine')
  if (s.kind === 'command' && !s.script?.trim()) return t('write the command')
  if (s.kind === 'until' && s.check === 'port' && !(s.port && s.port > 0 && s.port < 65536)) return t('enter the port')
  if (s.kind === 'call' && !/^https?:\/\/[^\s/?#\\]+([/?#].*)?$/i.test(s.url ?? '')) return t('enter an address such as https://example.com/hook')
  if ((s.kind === 'tell' || s.kind === 'ask') && !s.text?.trim()) return t('write the message')
  return ''
}

/** What is still missing, '' when it can be saved. */
export function workflowProblem(w: Workflow): string {
  if (!w.name.trim()) return t('Give it a name')
  if (w.when.kind === 'alert' && !w.when.alerts?.length) return t('Choose the alerts that start it')
  if (!w.steps.length) return t('Add a step')
  for (const s of [...w.steps, ...w.onFailure]) {
    const p = stepProblem(s)
    if (p) return `${STEP_NAMES[s.kind]}: ${p}`
  }
  return ''
}

const blank = (o: Partial<Workflow>): Workflow => ({ id: '', name: '', enabled: true, when: { kind: 'manual' }, steps: [], onFailure: [], ...o })
const step = (kind: StepKind, o: Partial<Step> = {}): Step => ({ ...newStep(kind), ...o })

/** Starting points: only the machines are left to choose. */
export const TEMPLATES: { title: string; hint: string; make: () => Workflow }[] = [
  { title: t('Empty'), hint: t('Start with nothing'), make: () => blank({}) },
  {
    title: t('Update safely'), hint: t('Snapshot, update, restart, check'),
    make: () => blank({
      name: t('Update safely'),
      steps: [
        step('snapshot'),
        step('command', { seconds: 3600, script: 'if command -v apt-get >/dev/null; then\n  export DEBIAN_FRONTEND=noninteractive\n  apt-get update && apt-get -y upgrade\nelse\n  dnf -y upgrade\nfi\n' }),
        step('power', { action: 'reboot' }), step('wait', { seconds: 20 }), step('until', { check: 'agent' }),
      ],
      onFailure: [step('tell', { text: '{workflow}: {error}' })],
    }),
  },
  {
    title: t('Start again when it is down'), hint: t('When a machine that should run does not'),
    make: () => blank({
      name: t('Start again when it is down'), when: { kind: 'alert', alerts: ['vm.down', 'vm.crashed'], machines: [] },
      steps: [step('power', { action: 'start', machines: [TRIGGER] }), step('until', { check: 'agent', machines: [TRIGGER] }), step('tell', { text: '{workflow}: {alert}' })],
    }),
  },
  {
    title: t('Nightly backup with the service stopped'), hint: t('Stop a service, back up, start it again'),
    make: () => blank({
      name: t('Nightly backup with the service stopped'), when: { kind: 'time', every: 'daily', at: '02:30' },
      steps: [step('command', { script: 'systemctl stop myservice' }), step('backup', { goOn: true }), step('command', { script: 'systemctl start myservice' })],
      onFailure: [step('command', { script: 'systemctl start myservice' }), step('tell', { text: '{workflow}: {error}' })],
    }),
  },
]
