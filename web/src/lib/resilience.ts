// Health of this host's hardware, emptying the host, and application checks.
// Mirrors internal/resilience and internal/api/resilience*.go.
import { api, type Job } from './api'
import { list } from './reply'

export type Urgency = 'now' | 'days' | 'weeks' | 'watch'
export interface Finding { id: string; part: string; name: string; urgency: Urgency; text: string; hostAtRisk: boolean; key: string; since: string }
export interface Reading { part: string; device: string; name: string; metric: string; value: number; limit?: number; counter?: boolean }
export interface Source { name: string; ok: boolean; note?: string; package?: string }
export interface HostHealth {
  at: string
  readings: Reading[]
  sources: Source[]
  findings: Finding[]
  settings: { autoEvacuate: boolean; lastEvacuation?: string }
  clustered: boolean
  refused?: string
}
export interface Point { t: string; v: number }
export interface PlannedMove { vmUuid: string; vmName: string; targetHostId: string; targetHostName: string; memKiB: number }
export interface Evacuation { moves: PlannedMove[]; stays: string[]; problems: string[]; job?: string }
/** One host and whether it can be switched off. */
export interface HostPowerRow {
  id: string
  name: string
  self: boolean
  awake: boolean
  asleep: boolean
  since?: string
  by?: string
  maySleep: boolean
  proven: boolean
  stays: boolean
  ways: string[]
  blockers: string[]
  idleSince?: string
  canEmpty: boolean
}
export interface HostPower { clustered: boolean; auto: boolean; idleMinutes: number; gather: boolean; hosts: HostPowerRow[] }

export type CheckKind = 'tcp' | 'http' | 'service' | 'heartbeat'
export interface Check { kind: CheckKind; port?: number; tls?: boolean; path?: string; status?: number; name?: string; maxAgeSec?: number }
export interface Watch {
  enabled: boolean
  checks: Check[]
  everySec: number
  failures: number
  bootSec: number
  service: string
  restartMachine: boolean
  move: boolean
  dependsOn: string[]
}
export type Step = 'service' | 'machine' | 'move' | 'give-up'
export interface SavedWatch extends Watch { uuid: string; done?: { at: string; step: Step }[] }
export type AppHealth = '' | 'ok' | 'failing' | 'down' | 'unknown' | 'quiet'
export interface AppState { health: AppHealth; note?: string; at: string; fails: number; results: { check: string; ok: boolean; unknown: boolean; note?: string }[]; tried: Step[] | null; gaveUp: boolean }
export interface AppChecks { watch: SavedWatch | null; state: AppState | null; clustered: boolean }

const enc = encodeURIComponent
const base = '/api/v1/resilience'
const health = (h: HostHealth): HostHealth => ({ ...h, readings: list(h.readings), sources: list(h.sources), findings: list(h.findings) })
const power = (p: HostPower): HostPower => ({ ...p, hosts: list(p.hosts).map((h) => ({ ...h, ways: list(h.ways), blockers: list(h.blockers) })) })

export const resilience = {
  health: async () => health(await api.get<HostHealth>(`${base}/health`)),
  look: async () => health(await api.post<HostHealth>(`${base}/health/look`)),
  saveHealth: async (autoEvacuate: boolean) => health(await api.put<HostHealth>(`${base}/health/settings`, { autoEvacuate })),
  history: async (key: string) => list((await api.get<{ points: Point[] }>(`${base}/health/history?key=${enc(key)}`)).points),
  evacuation: async (): Promise<Evacuation> => {
    const e = await api.get<Evacuation>(`${base}/evacuation`)
    return { ...e, moves: list(e.moves), stays: list(e.stays), problems: list(e.problems) }
  },
  evacuate: () => api.post<Job>(`${base}/evacuation`),
  power: async () => power(await api.get<HostPower>(`${base}/power`)),
  savePower: async (s: { auto: boolean; idleMinutes: number; gather: boolean; maySleep: string[] }) => power(await api.put<HostPower>(`${base}/power`, s)),
  /** empty: its machines move to other hosts first; the job runs on that host. */
  sleep: (id: string, empty = false) => api.post<{ ok: boolean; job?: Job }>(`${base}/power/${enc(id)}/sleep`, { empty }),
  wake: (id: string) => api.post<Job>(`${base}/power/${enc(id)}/wake`),
  appChecks: (uuid: string) => api.get<AppChecks>(`/api/v1/domains/${enc(uuid)}/app-checks`),
  saveAppChecks: (uuid: string, w: Watch) => api.put<AppChecks>(`/api/v1/domains/${enc(uuid)}/app-checks`, w),
  deleteAppChecks: (uuid: string) => api.delete(`/api/v1/domains/${enc(uuid)}/app-checks`),
}

/** The key of a reading's history. */
export const keyOf = (r: Reading) => `${r.part}/${r.device}/${r.metric}`

/** SVG points of a history, drawn into w × h. A flat line lies in the middle. */
export function chartPoints(pts: Point[], w: number, h: number): string {
  if (pts.length < 2) return ''
  const xs = pts.map((p) => Date.parse(p.t))
  const vs = pts.map((p) => p.v)
  const [x0, x1, lo, hi] = [Math.min(...xs), Math.max(...xs), Math.min(...vs), Math.max(...vs)]
  return pts.map((p, i) => `${(((xs[i] - x0) / (x1 - x0 || 1)) * w).toFixed(1)},${(hi === lo ? h / 2 : h - ((p.v - lo) / (hi - lo)) * h).toFixed(1)}`).join(' ')
}

export const newWatch = (): Watch => ({ enabled: true, checks: [{ kind: 'tcp', port: 443 }], everySec: 30, failures: 3, bootSec: 180, service: '', restartMachine: true, move: false, dependsOn: [] })

export function newCheck(kind: CheckKind): Check {
  if (kind === 'tcp') return { kind, port: 443 }
  if (kind === 'http') return { kind, port: 80, path: '/' }
  return kind === 'service' ? { kind, name: '' } : { kind, name: 'app', maxAgeSec: 120 }
}

const SERVICE = /^[A-Za-z0-9_][A-Za-z0-9@._:-]{0,127}$/
const BEAT = /^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$/

/** What is still missing before the checks can be saved (the daemon checks the same). */
export function missing(w: Watch): '' | 'check' | 'port' | 'service' | 'path' | 'beat' {
  if (w.enabled && !w.checks.length) return 'check'
  if (w.service && !SERVICE.test(w.service)) return 'service'
  for (const c of w.checks) {
    if ((c.kind === 'tcp' || c.kind === 'http') && !(Number.isInteger(c.port) && c.port! >= 1 && c.port! <= 65535)) return 'port'
    if (c.kind === 'http' && !/^\/\S*$/.test(c.path ?? '')) return 'path'
    if (c.kind === 'service' && !SERVICE.test(c.name ?? '')) return 'service'
    if (c.kind === 'heartbeat' && !BEAT.test(c.name ?? '')) return 'beat'
  }
  return ''
}
