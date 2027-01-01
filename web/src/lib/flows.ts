// The Traffic page: who talks to whom, proposed rules, segments by tag and "why does this not
// get through?". Mirrors internal/flows and internal/api/flows.go.
import { api, ApiError, type Job } from './api'
import type { FirewallRule } from './enterprise'
import { t } from './i18n.svelte'
import { list } from './reply'

const enc = encodeURIComponent

export interface Flow {
  /** "m:<uuid>" a machine, "a:<address>" outside, "host", or "outside" for many together. */
  from: string
  to: string
  protocol: string
  port?: number
  conns: number
  bytes?: number
  unanswered?: number
  first: string
  last: string
}
export interface Blocked extends Flow {
  own?: boolean
}
export interface TrafficTag {
  id: string
  name: string
  machines: string[]
  profiles?: string[]
  projects?: string[]
  prefix?: string
  /** The machines that have it now. */
  members: string[]
}
export interface Allow {
  from: string
  protocol: string
  ports?: string
  comment?: string
}
export interface Segment {
  tag: string
  allow: Allow[]
  mode: 'watch' | 'enforce'
  ping: boolean
  since?: string
  blocks: number
  problem?: string
  waiting?: string[]
}
export interface TrafficMachine {
  id: string
  name: string
  on: boolean
  host?: string
  project?: string
  profiles?: string[]
}
export interface TrafficSettings {
  sniff: boolean
  keepDays: number
}
export interface Overview {
  source: string
  missing: { id: string; text: string; detail?: string }[]
  since?: string
  settings: TrafficSettings
  trial?: { what: string; until: string; seconds: number; error?: string }
  tags: TrafficTag[]
  segments: Segment[]
  machines: TrafficMachine[]
  counters: { machine: string; name: string; in: number; out: number }[]
}
export interface ProposedRule extends FirewallRule {
  source: string
  conns: number
  bytes?: number
  last: string
}
export interface Skipped extends Flow {
  reason: string
}
export interface Proposal {
  machine: string
  name: string
  sentence: string
  rules: ProposedRule[]
  skipped: Skipped[]
  warnings: string[]
  since?: string
  ports: { id: string; ip?: string }[]
}
export interface Draft {
  segment: Segment
  skipped: Skipped[]
  warnings: string[]
}
export interface Answer {
  verdict: 'blocked' | 'open' | 'unknown'
  sentence: string
  fix?: string
  steps: { what: string; state: 'ok' | 'blocked' | 'unknown'; text: string }[]
}

const whole = (o: Overview): Overview => ({
  ...o,
  missing: list(o.missing),
  tags: list(o.tags).map((x) => ({ ...x, machines: list(x.machines), members: list(x.members) })),
  segments: list(o.segments).map((s) => ({ ...s, allow: list(s.allow) })),
  machines: list(o.machines),
  counters: list(o.counters),
})
const P = '/api/v1/traffic'

export interface AttackEnd { id: string; name: string; host?: string }
export interface Attack { rule: number; what: string; category: string; severity: number; from: string; to: string; port?: number; protocol: string; bridge: string; times: number; first: string; last: string; fromMachine?: AttackEnd; toMachine?: AttackEnd }
export interface QuietRule { rule: number; address?: string; what?: string }
export interface AttackState { on: boolean; running: boolean; doing?: string; error?: string; installed: boolean; bridges: string[]; rules: number; rulesFrom?: string; quiet: QuietRule[]; found: Attack[] }
const attackState = (x: AttackState): AttackState => ({ ...x, bridges: list(x.bridges), quiet: list(x.quiet), found: list(x.found) })
/** Attacks seen on the bridges of the host that is shown (docs/traffic.md). */
export const attacks = {
  state: async () => attackState(await api.get<AttackState>(`${P}/attacks`)),
  on: () => api.post<Job>(`${P}/attacks/on`, {}),
  off: async () => attackState(await api.post<AttackState>(`${P}/attacks/off`, {})),
  hush: async (q: QuietRule, heard = false) => attackState(await api.put<AttackState>(`${P}/attacks/quiet`, { ...q, heard })),
  clear: async () => attackState(await api.delete<AttackState>(`${P}/attacks`)),
}

export const traffic = {
  overview: async () => whole(await api.get<Overview>(P)),
  flows: async (days: number) => {
    const r = await api.get<{ flows: Flow[]; names: Record<string, string> }>(`${P}/flows?days=${days}`)
    return { flows: list(r.flows), names: r.names ?? {} }
  },
  settings: async (s: TrafficSettings) => whole(await api.put<Overview>(`${P}/settings`, s)),
  countBytes: async () => whole(await api.post<Overview>(`${P}/count-bytes`, {})),
  propose: async (uuid: string, days: number): Promise<Proposal> => {
    const p = await api.get<Proposal>(`${P}/proposals/${enc(uuid)}?days=${days}`)
    return { ...p, rules: list(p.rules), skipped: list(p.skipped), warnings: list(p.warnings), ports: list(p.ports) }
  },
  apply: async (uuid: string, rules: FirewallRule[], port = '') => whole(await api.post<Overview>(`${P}/proposals/${enc(uuid)}/apply`, { rules, port })),
  saveTag: async (x: Omit<TrafficTag, 'members'>) => {
    const { id, ...body } = x
    return whole(await api.put<Overview>(`${P}/tags/${enc(id)}`, body))
  },
  deleteTag: (id: string) => api.delete(`${P}/tags/${enc(id)}`),
  draft: async (tag: string, days: number): Promise<Draft> => {
    const d = await api.get<Draft>(`${P}/tags/${enc(tag)}/proposal?days=${days}`)
    return { segment: { ...d.segment, allow: list(d.segment?.allow) }, skipped: list(d.skipped), warnings: list(d.warnings) }
  },
  saveSegment: async (tag: string, allow: Allow[], ping: boolean, confirmed: boolean) => whole(await api.put<Overview>(`${P}/segments/${enc(tag)}`, { allow, ping, confirmed })),
  deleteSegment: (tag: string) => api.delete(`${P}/segments/${enc(tag)}`),
  blocked: async (tag: string) => list((await api.get<{ blocked: Blocked[] }>(`${P}/segments/${enc(tag)}/blocked`)).blocked),
  enforce: async (tag: string, confirmed: boolean) => whole(await api.post<Overview>(`${P}/segments/${enc(tag)}/enforce`, { confirmed })),
  watch: async (tag: string) => whole(await api.post<Overview>(`${P}/segments/${enc(tag)}/watch`, {})),
  endTrial: async (keep: boolean) => whole(await api.post<Overview>(`${P}/trial/${keep ? 'keep' : 'undo'}`, {})),
  explain: async (q: { from: string; to: string; protocol: string; port: number }) => {
    const a = await api.get<Answer>(`${P}/explain?from=${enc(q.from)}&to=${enc(q.to)}&protocol=${enc(q.protocol)}&port=${q.port}`)
    return { ...a, steps: list(a.steps) }
  },
}

/** What a segment would block, when that is why it was not put in force. */
export const wouldBlock = (e: unknown): Blocked[] | null =>
  e instanceof ApiError && e.status === 409 && Array.isArray(e.body.blocked) ? (e.body.blocked as Blocked[]) : null

export const service = (f: { protocol: string; port?: number }) => (f.port ? `${f.protocol} ${f.port}` : f.protocol)

export function partyName(p: string, names: Record<string, string>): string {
  if (p === 'host') return t('This host')
  if (p === 'outside') return t('Outside')
  if (p.startsWith('m:')) return names[p.slice(2)] ?? p.slice(2, 10)
  return p.slice(2)
}

/** What is missing, in the user's language; anything unknown as the daemon says it. */
export function missingText(m: { id: string; text: string }): string {
  switch (m.id) {
    case 'table': return t("The kernel's connection table cannot be read, so only how much each machine sends and receives is known, not with whom.")
    case 'bridge': return t('Machines on the same bridge talk to each other without the connection table seeing it. Connections that pass through this host are complete.')
    case 'bytes': return t('The kernel does not count bytes per connection, so amounts are missing.')
    case 'sniff': return t('Connections inside a bridge are not seen: tcpdump does not run.')
  }
  return m.text
}

// ---- The map -------------------------------------------------------------------------------------

export interface MapNode {
  id: string
  label: string
  kind: 'machine' | 'tag' | 'host' | 'outside' | 'rest'
  x: number
  y: number
}
export interface MapEdge {
  from: string
  to: string
  conns: number
  bytes: number
  services: string[]
  /** 1 to 6, by how busy it is. */
  width: number
}

/** Who stands for a party on the map: addresses outside are one, machines may be folded by tag. */
export function placeOf(p: string, tags: TrafficTag[], byTag: boolean): string {
  if (p.startsWith('a:')) return 'outside'
  if (byTag && p.startsWith('m:')) {
    // The tag with the fewest machines says most about one.
    const g = tags.filter((x) => x.members.includes(p.slice(2))).sort((a, b) => a.members.length - b.members.length)[0]
    if (g) return 't:' + g.id
  }
  return p
}

/** Nodes on an ellipse, the busiest first; what does not fit becomes one node. */
export function trafficMap(flows: Flow[], names: Record<string, string>, tags: TrafficTag[], byTag: boolean, w = 920, h = 460, most = 20): { nodes: MapNode[]; edges: MapEdge[] } {
  const busy = new Map<string, number>()
  const place = (p: string) => placeOf(p, tags, byTag)
  for (const f of flows) for (const p of new Set([place(f.from), place(f.to)])) busy.set(p, (busy.get(p) ?? 0) + f.conns)
  const order = [...busy.keys()].sort((a, b) => busy.get(b)! - busy.get(a)! || a.localeCompare(b))
  const shown = new Set(order.slice(0, order.length > most ? most - 1 : most))
  const at = (p: string) => (shown.has(place(p)) ? place(p) : 'rest')
  const edges = new Map<string, MapEdge>()
  for (const f of flows) {
    const from = at(f.from)
    const to = at(f.to)
    if (from === to) continue
    const k = `${from} ${to}`
    const e = edges.get(k) ?? { from, to, conns: 0, bytes: 0, services: [], width: 1 }
    e.conns += f.conns
    e.bytes += f.bytes ?? 0
    if (!e.services.includes(service(f))) e.services.push(service(f))
    edges.set(k, e)
  }
  const top = Math.max(1, ...[...edges.values()].map((e) => Math.log1p(e.conns)))
  for (const e of edges.values()) e.width = 1 + (5 * Math.log1p(e.conns)) / top
  const ids = [...shown].sort()
  if (order.length > shown.size) ids.push('rest')
  const nodes = ids.map((id, i): MapNode => {
    const a = (2 * Math.PI * i) / ids.length - Math.PI / 2
    return {
      id,
      label: id === 'rest' ? t('{n} more', { n: order.length - shown.size }) : id.startsWith('t:') ? (tags.find((x) => 't:' + x.id === id)?.name ?? id.slice(2)) : partyName(id, names),
      kind: id === 'rest' || id === 'host' || id === 'outside' ? id : id.startsWith('t:') ? 'tag' : 'machine',
      x: Math.round(w / 2 + Math.cos(a) * (w / 2 - 110)),
      y: Math.round(h / 2 + Math.sin(a) * (h / 2 - 40)),
    }
  })
  return { nodes, edges: [...edges.values()] }
}

/** A curve from a to b that bends to one side, so both directions are seen. */
export function curve(a: { x: number; y: number }, b: { x: number; y: number }): string {
  const mx = (a.x + b.x) / 2 + (b.y - a.y) * 0.14
  const my = (a.y + b.y) / 2 - (b.x - a.x) * 0.14
  // Two halves: the arrowhead sits on the point between them.
  const r = Math.round
  const [lx, ly, rx, ry] = [(a.x + mx) / 2, (a.y + my) / 2, (mx + b.x) / 2, (my + b.y) / 2]
  return `M${a.x} ${a.y}Q${r(lx)} ${r(ly)} ${r((lx + rx) / 2)} ${r((ly + ry) / 2)}Q${r(rx)} ${r(ry)} ${b.x} ${b.y}`
}

/** "tag web may connect on tcp 5432" in words. */
export function allowText(a: Allow, tags: TrafficTag[]): string {
  const id = a.from.startsWith('tag:') ? a.from.slice(4) : ''
  const who = id ? t('tag {name}', { name: tags.find((x) => x.id === id)?.name ?? id }) : a.from === 'any' ? t('anyone') : a.from
  return `${who} → ${a.protocol === 'all' ? t('everything') : a.ports ? `${a.protocol} ${a.ports}` : a.protocol}`
}

/** What keeps an entry from being saved, or "". */
export function allowProblem(a: Allow): string {
  if (!a.from) return t('Choose who may connect.')
  if (a.from !== 'any' && !a.from.startsWith('tag:') && !/^[0-9a-fA-F.:]+(\/\d{1,3})?$/.test(a.from)) return t('The source is an address or a network such as 192.168.1.0/24.')
  if (a.ports && !/^\d{1,5}(-\d{1,5})?$/.test(a.ports)) return t('Ports are one number or a range, such as 5432 or 8000-8100.')
  if (a.ports) {
    const [x, y = x] = a.ports.split('-').map(Number)
    if (x < 1 || y > 65535 || y < x) return t('Ports are one number or a range, such as 5432 or 8000-8100.')
  }
  return ''
}
