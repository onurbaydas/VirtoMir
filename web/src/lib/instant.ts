// Machines started straight from backups, proofs of backups and the comparison of backups
// (docs/instant.md).
import { api, scoped, type Job } from './api'
import { t } from './i18n.svelte'
import { list } from './reply'

export interface InstantSession {
  id: string
  state: 'starting' | 'running' | 'moving' | 'moved' | 'discarding'
  machine: { uuid: string; name: string; backup: string; domain: string; origin: string; created: string; pool: string; needBytes: number; notes: string[] }
  network: string
  by: string
  started: string
  readySec?: number
  finished?: string
  error?: string
  untouched?: boolean
}

/** A backup that is on for what is in it. */
export interface BackupLook extends InstantSession {
  found: { engine: string; version: string; databases: { name: string; sizeBytes: number; tables: number }[]; error?: string }[]
  mailboxes: { path: string; kind: 'maildir' | 'mbox'; who: string; folder: string; messages: number; sizeBytes: number }[]
  ready?: boolean
  windows?: boolean
  until?: string
}
export interface InsideFile { name: string; path: string; type: string; folder: boolean; sizeBytes: number; changed: string }
export interface InsideMail { messages: { id: string; from: string; to: string; subject: string; date: string; sizeBytes: number }[]; searched: number; more: boolean }
export const ENGINES: Record<string, string> = { mysql: 'MariaDB / MySQL', postgresql: 'PostgreSQL', mongodb: 'MongoDB' }

export type CheckKind = 'service' | 'port' | 'http'
export interface ProofCheck {
  kind: CheckKind
  name?: string
  port?: number
  tls?: boolean
  path?: string
  text?: string
}
export interface ProofMachine {
  uuid: string
  name: string
  checks: ProofCheck[]
  wait?: number
}
export interface ProofPlan {
  id: string
  name: string
  enabled: boolean
  every: 'monthly' | 'weekly'
  day: number
  weekday: number
  at: string
  machines: ProofMachine[]
  recovery?: string
  bootMinutes: number
  checkMinutes: number
  lastRun?: string
  nextRun?: string
}
export type ProofOutcome = 'passed' | 'failed' | 'unclear'
export interface ProvenGuest {
  uuid: string
  name: string
  backup: string
  backupTime: string
  result: ProofOutcome
  reason: string
  os?: string
  readySec: number
  bootSec: number
  checks: (ProofCheck & { ok: boolean; unknown?: boolean; detail?: string })[]
  screen: boolean
}
export interface Proof {
  id: string
  plan?: string
  name: string
  by: string
  started: string
  finished: string
  result: ProofOutcome
  machines: ProvenGuest[]
}
export interface Measure {
  backup: string
  created: string
  changed: number
  noise: number
  turned: number
  samples: number
  verdict: 'first' | 'learning' | 'clean' | 'suspicious' | 'after'
  usualChanged: number
  usualTurned: number
  fine?: boolean
}
export interface Sense {
  uuid: string
  name: string
  state: 'learning' | 'clean' | 'suspicious'
  learned: number
  needed: number
  lastClean: string
  measures: Measure[]
}
export interface InstantOverview {
  settings: { senseOff: boolean; moveLimitMiB: number }
  sessions: InstantSession[]
  looks: BackupLook[]
  plans: ProofPlan[]
  proofs: Proof[]
  senses: Sense[]
}

const base = '/api/v1/instant'
const enc = encodeURIComponent
/** host: the cluster member the backup is on, when it is not the one shown. */
const at = (path: string, host?: string) => (host ? `/api/v1/hosts/${enc(host)}/instant${path}` : base + path)
const linked = (path: string, host?: string) => (host ? at(path, host) : scoped(at(path)))

export const instant = {
  overview: async (host?: string): Promise<InstantOverview> => {
    const r = await api.get<Partial<InstantOverview>>(at('', host))
    return {
      settings: r.settings ?? { senseOff: false, moveLimitMiB: 0 },
      sessions: list(r.sessions).map((s) => ({ ...s, machine: { ...s.machine, notes: list(s.machine?.notes) } })),
      looks: list(r.looks).map((s) => ({ ...s, found: list(s.found).map((f) => ({ ...f, databases: list(f.databases) })), mailboxes: list(s.mailboxes) })),
      plans: list(r.plans).map((p) => ({ ...p, machines: list(p.machines).map((m) => ({ ...m, checks: list(m.checks) })) })),
      proofs: list(r.proofs).map((p) => ({ ...p, machines: list(p.machines).map((m) => ({ ...m, checks: list(m.checks) })) })),
      senses: list(r.senses).map((s) => ({ ...s, measures: list(s.measures) })),
    }
  },
  saveSettings: (s: InstantOverview['settings']) => api.put<InstantOverview['settings']>(`${base}/settings`, s),
  start: (r: { backup: string; name: string; pool: string; network: string; force: boolean }, host?: string) => api.post<Job>(at('/sessions', host), r),
  prove: (backup: string, host?: string) => api.post<Job>(at('/prove', host), { backup }),
  move: (id: string) => api.post<Job>(`${base}/sessions/${enc(id)}/move`, {}),
  discard: (id: string, host?: string) => api.delete<void>(at(`/sessions/${enc(id)}`, host)),
  look: (backup: string, host?: string) => api.post<Job>(at('/looks', host), { backup }),
  tables: async (id: string, engine: string, db: string, host?: string) =>
    list((await api.get<{ tables: string[] }>(at(`/looks/${enc(id)}/databases/${enc(engine)}/${enc(db)}/tables`, host))).tables),
  dumpURL: (id: string, engine: string, db: string, table = '', host?: string) => {
    return linked(`/looks/${enc(id)}/databases/${enc(engine)}/${enc(db)}/dump${table ? `?table=${enc(table)}` : ''}`, host)
  },
  folder: async (id: string, path: string, host?: string) => list((await api.get<{ files: InsideFile[] }>(at(`/looks/${enc(id)}/folder?path=${enc(path)}`, host))).files),
  messages: async (id: string, path: string, search = '', host?: string): Promise<InsideMail> => {
    const r = await api.get<Partial<InsideMail>>(at(`/looks/${enc(id)}/messages?path=${enc(path)}&search=${enc(search)}`, host))
    return { messages: list(r.messages), searched: r.searched ?? 0, more: !!r.more }
  },
  fileURL: (id: string, path: string, folder = false, host?: string) => linked(`/looks/${enc(id)}/file?path=${enc(path)}${folder ? '&folder=1' : ''}`, host),
  messageURL: (id: string, path: string, message = '', host?: string) => linked(`/looks/${enc(id)}/message?path=${enc(path)}${message ? `&id=${enc(message)}` : ''}`, host),
  savePlan: (p: ProofPlan) => api.put<ProofPlan>(`${base}/plans`, p),
  removePlan: (id: string) => api.delete<void>(`${base}/plans/${enc(id)}`),
  runPlan: (id: string) => api.post<Job>(`${base}/plans/${enc(id)}/run`, {}),
  fine: (machine: string, backup: string) => api.post<void>(`${base}/senses/${enc(machine)}/fine`, { backup }),
  reportURL: (id: string) => scoped(`${base}/proofs/${enc(id)}/report`),
  screenURL: (id: string, n: number) => scoped(`${base}/proofs/${enc(id)}/screens/${n}`),
}

/** A name for the copy that a machine may have. */
export const instantName = (domain: string) => `${(domain.replace(/[^A-Za-z0-9._+-]+/g, '-').replace(/^[^A-Za-z0-9]+/, '') || 'machine').slice(0, 56)}-now`

const pct = (n: number) => (n > 0 && n < 0.1 ? (n * 100).toFixed(1) : Math.round(n * 100).toString())

/** Why a backup is suspicious, in one sentence. */
export const senseReason = (m: Measure) =>
  t('{changed}% of its data changed since the backup before it (usually about {usual}%), {noise}% of what changed looks encrypted now, and {turned}% of the overwritten data could be read before and cannot any more.', {
    changed: pct(m.changed),
    usual: pct(m.usualChanged),
    noise: pct(m.noise),
    turned: pct(m.turned),
  })

export function checkLabel(c: ProofCheck): string {
  if (c.kind === 'service') return t('Service {name}', { name: c.name ?? '' })
  if (c.kind === 'port') return t('Port {port}', { port: c.port ?? 0 })
  return `${c.tls ? 'https' : 'http'} :${c.port}${c.path || '/'}`
}

/** What people check most. */
export const PRESETS: { label: string; check: ProofCheck }[] = [
  { label: 'HTTP (80)', check: { kind: 'http', port: 80, path: '/' } },
  { label: 'HTTPS (443)', check: { kind: 'http', port: 443, tls: true, path: '/' } },
  { label: 'PostgreSQL (5432)', check: { kind: 'port', port: 5432 } },
  { label: 'MySQL, MariaDB (3306)', check: { kind: 'port', port: 3306 } },
  { label: 'SQL Server (1433)', check: { kind: 'port', port: 1433 } },
  { label: 'SSH (22)', check: { kind: 'port', port: 22 } },
  { label: 'RDP (3389)', check: { kind: 'port', port: 3389 } },
]

export const newPlan = (): ProofPlan => ({
  id: '', name: t('Monthly proof'), enabled: true, every: 'monthly', day: 1, weekday: 0, at: '04:00', machines: [], recovery: '', bootMinutes: 10, checkMinutes: 5,
})

/** What keeps a plan from being saved, or ''. */
export function planProblem(p: ProofPlan): string {
  if (!p.name.trim()) return t('Give the proof a name.')
  if (!p.recovery && !p.machines.length) return t('Pick at least one machine.')
  for (const m of p.machines)
    for (const c of m.checks) {
      if (c.kind === 'service' && !/^[A-Za-z0-9_][A-Za-z0-9@._:$-]*$/.test(c.name ?? '')) return t('{name}: give the service its name, for example postgresql.', { name: m.name })
      if (c.kind !== 'service' && !(Number.isInteger(c.port) && c.port! >= 1 && c.port! <= 65535)) return t('{name}: a port is 1 to 65535.', { name: m.name })
      if (c.kind === 'http' && !/^\/[A-Za-z0-9/._~%?&=+,:@-]*$/.test(c.path || '/')) return t('{name}: the path looks like /health.', { name: m.name })
    }
  return ''
}
