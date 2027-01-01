// The operating systems of servers (ADR-0087): this host, its machines and servers over SSH.
// Mirrors internal/admin and internal/api/servers.go, servercalls.go.

import { api, errorText, type Job } from './api'
import { t } from './i18n.svelte'
import { track } from './jobs'
import { list } from './reply'
import { router } from './router.svelte'
import { toasts } from './toast.svelte'

const enc = encodeURIComponent

export interface Disk { device: string; type: string; path: string; totalBytes: number; usedBytes: number }
export interface System {
  hostname: string; os: string; osId: string; kernel: string; arch: string; virtual?: string; boot: string; now: string; timezone: string; ntp: boolean; synced: boolean
  locale: string; cpus: number; cpuModel: string; load: number[]; memoryBytes: number; memoryUsedBytes: number; swapBytes: number; swapUsedBytes: number
  disks: Disk[]; addresses: string[]; failedUnits: string[]; rebootRequired: boolean; selinux?: string; sessions: string[]; systemd: boolean; packageManager: string
}
export interface Seen { at: string; error?: string; system: System; securityUpdates: number; updates: number; certificates: Record<string, number> }
export interface ServerRow {
  id: string; name: string; kind: 'host' | 'machine' | 'server'; state?: string; way: '' | 'local' | 'agent' | 'ssh'; address?: string; user?: string; entry?: string; hint?: string
  watched: boolean; seen?: Seen
}
export interface Unit { name: string; type: string; description: string; active: string; sub: string; startup?: string; carrier?: boolean }
export interface UnitDetail extends Unit {
  path: string; text: string; dropIns: string[]; since?: string; pid?: number; memoryBytes?: number; cpuSeconds?: number; tasks?: number; restarts: number; result?: string; user?: string; command?: string
  requires: string[]; after: string[]; neededBy: string[]; triggers: string[]; next?: string; last?: string; documents: string[]; own: boolean; override: string
}
export interface Process { pid: number; parent: number; user: string; state: string; nice: number; threads: number; cpuPercent: number; memoryBytes: number; seconds: number; command: string }
export interface LogEntry { time: string; priority: number; source: string; unit?: string; pid?: number; message: string }
export interface Package { name: string; version?: string; newVersion?: string; summary?: string; sizeBytes?: number; security?: boolean; installed: boolean }
export interface Updates { manager: string; checked?: string; packages: Package[]; rebootRequired: boolean; automatic: string }
export interface TextFile { path: string; content: string; hash: string; exists: boolean; mode: string; owner: string; changed?: string; check?: string; units: string[]; versions: string[] }
export interface Trial { pending: boolean; what?: string; seconds?: number }

export const servers = {
  list: async () => {
    const r = await api.get<{ servers: ServerRow[]; off: boolean }>('/api/v1/servers')
    return { servers: list(r.servers), off: !!r.off }
  },
  add: (b: { name: string; address: string; user: string; password: string; fingerprint: string; vm: string; via?: string }) => api.post<{ id: string }>('/api/v1/servers', b),
  remove: (entry: string) => api.delete<void>(`/api/v1/servers/${enc(entry)}`),
}
export const serverHref = (id: string, tab = '') => `/servers/${enc(id)}${tab ? '#' + encodeURI(tab).replace(/#/g, '%23') : ''}`
export const serverPath = (id: string, p: string) => `/api/v1/servers/${enc(id)}${p}`

/** A question to a server with its state: what came, what went wrong. The newest answer wins. */
export class Ask<T> {
  data = $state.raw<T | null>(null)
  error = $state('')
  busy = $state(false)
  #n = 0
  constructor(private ask: () => Promise<T>) {}
  load = async () => {
    const mine = ++this.#n
    this.busy = true
    try {
      const d = await this.ask()
      if (mine === this.#n) [this.data, this.error] = [d, '']
    } catch (e) {
      if (mine === this.#n) this.error = errorText(e)
    } finally {
      if (mine === this.#n) this.busy = false
    }
  }
}

/** One server, for the panels of its page. */
export class Srv {
  system = $state.raw<System | null>(null)
  trial = $state.raw<Trial | null>(null)
  name = $state('')
  constructor(readonly id: string) {}
  get windows() {
    return this.system?.osId === 'windows'
  }
  path = (p: string) => serverPath(this.id, p)
  get = <T>(p: string) => api.get<T>(this.path(p))
  post = <T = void>(p: string, b: unknown = {}) => api.post<T>(this.path(p), b)
  put = <T = void>(p: string, b: unknown = {}) => api.put<T>(this.path(p), b)
  del = (p: string) => api.delete<void>(this.path(p))
  href = (tab: string) => router.scoped(serverHref(this.id, tab))

  /** Does something and says how it went. */
  async change(fn: () => Promise<unknown>, done = ''): Promise<boolean> {
    try {
      await fn()
      if (done) toasts.push({ kind: 'info', title: done })
      return true
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
      return false
    }
  }
  /** Starts work that goes on by itself; after runs when it has succeeded. */
  async job(p: string, b: unknown, done: string, after?: () => void): Promise<boolean> {
    return this.change(async () => track(await this.post<Job>(p, b), { success: done, onSuccess: after }))
  }
  /** A change that could cut the server off: it waits to be kept. */
  async risky(fn: () => Promise<unknown>): Promise<boolean> {
    const ok = await this.change(fn)
    await this.loadTrial()
    return ok
  }
  loadTrial = async () => {
    try {
      this.trial = await this.get<Trial>('/trial')
    } catch {
      // While the network changes, nothing answers; the page asks again.
    }
  }
}

export const LOG_LEVELS = ['emerg', 'alert', 'crit', 'err', 'warning', 'notice', 'info', 'debug']

/** "3 d 4 h" of a number of seconds. */
export function span(sec: number): string {
  const [d, h, m] = [Math.floor(sec / 86400), Math.floor((sec % 86400) / 3600), Math.floor((sec % 3600) / 60)]
  return d ? t('{d} d {h} h', { d, h }) : h ? t('{h} h {m} min', { h, m }) : m ? t('{m} min', { m }) : t('{s} s', { s: Math.floor(sec) })
}

/** Splits what people type into a list: spaces, commas or new lines. */
export const words = (s: string) => s.split(/[\s,]+/).filter(Boolean)

/** The changed lines of a text, for a look before saving. */
export function changedLines(a: string, b: string): { kind: '+' | '-'; text: string }[] {
  const [x, y] = [a.split('\n'), b.split('\n')]
  let i = 0
  while (i < x.length && i < y.length && x[i] === y[i]) i++
  let j = 0
  while (j < x.length - i && j < y.length - i && x[x.length - 1 - j] === y[y.length - 1 - j]) j++
  const [p, q] = [x.slice(i, x.length - j), y.slice(i, y.length - j)]
  if (p.length * q.length > 250000) return [...p.map((text) => ({ kind: '-' as const, text })), ...q.map((text) => ({ kind: '+' as const, text }))]
  // The longest common lines stay out.
  const L = Array.from({ length: p.length + 1 }, () => new Uint32Array(q.length + 1))
  for (let m = p.length - 1; m >= 0; m--) for (let n = q.length - 1; n >= 0; n--) L[m][n] = p[m] === q[n] ? L[m + 1][n + 1] + 1 : Math.max(L[m + 1][n], L[m][n + 1])
  const out: { kind: '+' | '-'; text: string }[] = []
  let [m, n] = [0, 0]
  while (m < p.length || n < q.length) {
    if (m < p.length && n < q.length && p[m] === q[n]) (m++, n++)
    else if (n < q.length && (m === p.length || L[m][n + 1] > L[m + 1][n])) out.push({ kind: '+', text: q[n++] })
    else out.push({ kind: '-', text: p[m++] })
  }
  return out
}
