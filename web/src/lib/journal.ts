// Going back in time: what /api/v1/journals and a machine's /journal say. Mirrors internal/journal.

import { api, type Job } from './api'
import { t } from './i18n.svelte'
import { list } from './reply'

export type Mode = 'continuous' | 'interval'
export interface Settings { mode: Mode; pool: string; keepHours: number; maxGiB: number; intervalMinutes: number; enabled: boolean }
export interface Span { from: string; to: string; point?: boolean; open?: boolean }
export interface Bookmark { id: string; name: string; at: string }
export interface Activity { from: string; to: string; bytes: number }
export interface Timeline { disks: { target: string; size: number }[]; spans: Span[]; bookmarks: Bookmark[]; activity: Activity[]; logBytes: number; baseBytes: number; lagMs: number }
export type State = 'off' | 'starting' | 'copying' | 'comparing' | 'live' | 'between' | 'waiting' | 'held' | 'disabled'
export interface Journal extends Settings {
  uuid: string
  name: string
  state: State
  error?: string
  retry?: string
  copied: number
  sameStorage: boolean
  from?: string
  undo?: { at: string; moment: string }
  timeline: Timeline
}
export interface JournalView { protected: boolean; journal?: Journal; why?: string; interval: boolean; running: boolean; diskBytes: number; pools: string[] }
export interface ForeignJournal { uuid: string; name: string; host: string; pool: string }
export interface Colo { version: string; migration: boolean; replication: boolean; proxy: boolean; complete: boolean }
/** at is empty for the newest state. */
export interface MachineRequest { at?: string; name: string; pool: string; keepIdentity: boolean; sourceOff: boolean; disconnected: boolean }

const enc = encodeURIComponent
const of = (uuid: string, rest = '') => `/api/v1/domains/${enc(uuid)}/journal${rest}`
const clean = (j: Journal): Journal => ({
  ...j, timeline: { ...j.timeline, disks: list(j.timeline?.disks), spans: list(j.timeline?.spans), bookmarks: list(j.timeline?.bookmarks), activity: list(j.timeline?.activity) },
})

export const journals = {
  all: async () => list((await api.get<{ journals?: Journal[] | null }>('/api/v1/journals')).journals).map(clean),
  foreign: async () => list((await api.get<{ journals?: ForeignJournal[] | null }>('/api/v1/journals/foreign')).journals),
  colo: () => api.get<Colo>('/api/v1/journals/colo'),
  take: (pool: string, uuid: string) => api.post<Job>('/api/v1/journals/take', { pool, uuid }),
  async of(uuid: string): Promise<JournalView> {
    const v = await api.get<JournalView>(of(uuid))
    return { ...v, pools: list(v.pools), journal: v.journal && clean(v.journal) }
  },
  save: (uuid: string, s: Settings) => api.put<Journal>(of(uuid), s),
  remove: (uuid: string, data: boolean) => api.delete(of(uuid) + (data ? '?data=true' : '')),
  bookmark: (uuid: string, name: string, at?: string) => api.post<Bookmark>(of(uuid, '/bookmarks'), at ? { name, at } : { name }),
  dropBookmark: (uuid: string, id: string) => api.delete(of(uuid, `/bookmarks/${enc(id)}`)),
  machine: (uuid: string, q: MachineRequest) => api.post<Job>(of(uuid, '/machine'), q),
  back: (uuid: string, at: string) => api.post<Job>(of(uuid, '/back'), { at }),
  undo: (uuid: string) => api.post(of(uuid, '/undo')),
}

/** What is set when someone turns it on: enough room for a day of ordinary writing. */
export function defaults(v: JournalView): Settings {
  const gib = Math.ceil(v.diskBytes / 2 ** 30)
  return { mode: 'continuous', pool: v.pools.find((p) => p !== 'default') ?? v.pools[0] ?? '', keepHours: 24, maxGiB: Math.max(20, gib * 2), intervalMinutes: 5, enabled: true }
}

const ms = (s: string) => Date.parse(s)

/** First and last moment the slider covers; null while nothing is kept. */
export function range(spans: Span[], now = Date.now()): { from: number; to: number } | null {
  if (!spans.length) return null
  const from = Math.min(...spans.map((s) => ms(s.from)))
  return { from, to: Math.max(from, ...spans.map((s) => (s.open ? now : ms(s.to)))) }
}

/** The state one gets for a time: itself where every write is kept, else the last one before it. */
export function momentFor(spans: Span[], at: number, now = Date.now()): number | null {
  let best: number | null = null
  let first: number | null = null
  for (const s of spans) {
    const from = ms(s.from)
    const to = s.open ? now : ms(s.to)
    if (first === null || from < first) first = from
    if (at < from) continue
    const m = s.point ? from : Math.min(at, to)
    if (best === null || m > best) best = m
  }
  return best ?? first
}

/** Parts of the slider's line, in percent, where there is something to go back to. */
export function segments(spans: Span[], now = Date.now()): { left: number; width: number }[] {
  const r = range(spans, now)
  if (!r) return []
  const all = Math.max(1, r.to - r.from)
  return spans.map((s) => {
    const from = ms(s.from)
    const to = s.point ? from : s.open ? now : ms(s.to)
    return { left: ((from - r.from) / all) * 100, width: Math.max(0.4, ((to - from) / all) * 100) }
  })
}

/** How much was written in each of n equal parts of the range, 0 to 1. */
export function bars(tl: Pick<Timeline, 'spans' | 'activity'>, n: number, now = Date.now()): number[] {
  const out = new Array<number>(n).fill(0)
  const r = range(tl.spans, now)
  if (!r || r.to <= r.from) return out
  const step = (r.to - r.from) / n
  for (const a of tl.activity) {
    const from = Math.max(r.from, ms(a.from))
    const to = Math.min(r.to, Math.max(ms(a.to), ms(a.from) + 1))
    if (to <= from) continue
    const rate = a.bytes / (to - from)
    for (let i = Math.floor((from - r.from) / step); i < n && r.from + i * step < to; i++) {
      out[i] += rate * Math.max(0, Math.min(to, r.from + (i + 1) * step) - Math.max(from, r.from + i * step))
    }
  }
  const top = Math.max(...out)
  return top > 0 ? out.map((v) => v / top) : out
}

/** An exact time, with the fraction of the second that tells two writes apart. */
export const exact = (at: number | string) => new Date(at).toLocaleString(undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3 })

export function stateText(j: Journal): string {
  switch (j.state) {
    case 'live': return t('Every write is kept')
    case 'between': return t('A state is kept every {n} minutes', { n: j.intervalMinutes })
    case 'copying': return t('First copy: {p} %', { p: Math.floor(j.copied * 100) })
    case 'comparing': return t('Comparing the disks after a break: {p} %', { p: Math.floor(j.copied * 100) })
    case 'starting': return t('Starting…')
    case 'off': return t('The machine is off; it goes on when it starts')
    case 'held': return t('Paused while a backup, a snapshot or a move has the disks')
    case 'waiting': return t('Interrupted')
    case 'disabled': return t('Paused')
  }
}
export const tone = (s: State) => (s === 'live' || s === 'between' ? 'ok' : s === 'waiting' ? 'drop' : 'warn')
