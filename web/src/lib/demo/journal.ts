// The demo's journals: one machine has a day behind it, others can be recorded from now on.
import type { Job } from '../api'
import type { Journal, Settings, Span } from '../journal'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: v === undefined ? '' : JSON.stringify(v), type: 'application/json' })
const sorry = (error: string, status = 409) => json({ error }, status)
const H = 3600_000
const iso = (ms: number) => new Date(ms).toISOString()
type Kept = Settings & { uuid: string; name: string; since: number; bookmarks: { id: string; name: string; at: string }[]; undo?: { at: string; moment: string } }
const kept = new Map<string, Kept>()
const t0 = Date.now()
const first = w.machines.find((m) => m.name === 'db-01')
if (first)
  kept.set(first.uuid, {
    uuid: first.uuid, name: first.name, since: t0 - 23 * H, mode: 'continuous', pool: 'nas-nfs', keepHours: 24, maxGiB: 200, intervalMinutes: 5, enabled: true,
    copyTo: w.HOSTS.find((h) => h.id !== first.host)?.id, copyPool: 'default',
    bookmarks: [{ id: 'b1', name: 'Before the schema change', at: iso(t0 - 5.2 * H) }],
  })
let seq = 1

const folders = () => w.pools.filter((p) => p.type === 'dir' || p.type === 'netfs').map((p) => p.name)

function show(k: Kept): Journal {
  const now = Date.now()
  const on = k.enabled && w.byUUID(k.uuid)?.state === 'running'
  const from = Math.max(k.since, now - k.keepHours * H)
  const spans: Span[] = []
  const step = (k.intervalSeconds ?? 60) * 1e3
  if (k.mode === 'interval') for (let at = from; at <= now; at += Math.max(k.intervalMinutes * 60e3, (now - from) / 300)) spans.push({ from: iso(at), to: iso(at), point: true })
  else if (k.mode === 'ready') for (let at = now - ((now - from) % step); at >= from && spans.length < 300; at -= step) spans.unshift({ from: iso(at), to: iso(at), point: true })
  else if (now - from > 12 * H) spans.push({ from: iso(from), to: iso(now - 9 * H) }, { from: iso(now - 8.6 * H), to: iso(now), open: on })
  else spans.push({ from: iso(from), to: iso(now), open: on })
  const hours = (now - from) / H
  const n = Math.min(96, Math.ceil(hours * 4))
  const activity = Array.from({ length: n }, (_, i) => ({
    from: iso(from + (i * (now - from)) / n), to: iso(from + ((i + 1) * (now - from)) / n), bytes: Math.round((1.2 + Math.sin(i / 7) + (i % 31 === 9 ? 6 : 0)) * 9e7),
  }))
  const { since: _, ...rest } = k
  return {
    ...rest, state: !k.enabled ? 'disabled' : !on ? 'off' : k.mode === 'continuous' ? 'live' : 'between', copied: 1, copy: k.copyTo ? { state: now - k.since < 5000 ? 'first' : 'live', done: Math.min(1, (now - k.since) / 5000), until: iso(now - 1500) } : undefined, sameStorage: k.pool === 'default',
    timeline: { disks: [{ target: 'vda', size: 120 * 2 ** 30 }], spans, bookmarks: k.bookmarks.filter((b) => Date.parse(b.at) >= from), activity, logBytes: activity.reduce((s, a) => s + a.bytes, 0), baseBytes: 41 * 2 ** 30, ...(k.mode === 'ready' && spans.length ? { memory: spans[spans.length - 1].from, memoryBytes: 1.4 * 2 ** 30 } : {}), lagMs: on && k.mode === 'continuous' ? 380 : 0 },
  }
}

// eslint-disable-next-line @typescript-eslint/no-explicit-any
export function journalDemo(host: string, method: string, parts: string[], q: URLSearchParams, body: any, job: (kind: string, title: string, ms: number, done?: () => string | void) => Job, add: (m: { name: string; state: 'shutoff' }) => string) {
  if (parts[0] === 'journals') {
    if (method === 'GET' && !parts[1]) return json({ journals: [...kept.values()].map(show) })
    if (method === 'GET' && parts[1] === 'foreign')
      return json({ journals: [...kept.values()].filter((k) => k.copyTo === host).map((k) => ({ uuid: k.uuid, name: k.name, host: w.HOSTS.find((h) => h.id === w.byUUID(k.uuid)?.host)?.name ?? '', pool: k.copyPool, copy: true, complete: true, seen: iso(Date.now() - 1000) })) })
    if (method === 'GET' && parts[1] === 'pools') return json({ pools: folders() })
    if (method === 'DELETE' && parts[1] === 'copies') return sorry('The other host still writes this copy. Switch it off there first.')
    if (method === 'POST' && parts[1] === 'take') return sorry('The other host still writes this journal. Taking it over needs a host that has really failed, which the demo does not have.', 422)
    if (method === 'GET' && parts[1] === 'colo') return json({ version: '10.2.2', migration: true, replication: true, proxy: false, complete: false })
    return sorry('Not available in the demo: this needs a real host.', 422)
  }
  if (parts[0] !== 'domains' || parts[2] !== 'journal') return
  const m = w.byUUID(parts[1])
  if (!m) return sorry('machine not found', 404)
  const k = kept.get(m.uuid)
  const [, , , what, id] = parts
  if (!what) {
    if (method === 'GET')
      return json({ protected: !!k, journal: k && show(k), why: m.container ? 'Containers have no disk to record.' : undefined, interval: true, running: m.state === 'running', diskBytes: 41 * 2 ** 30, pools: folders() })
    if (method === 'PUT') {
      if (k && body.pool !== k.pool) return sorry(`The journal is in pool ${k.pool}. To move it, stop protecting the machine and delete the journal, then start again in the other pool.`)
      const next: Kept = { ...(k ?? { uuid: m.uuid, name: m.name, since: Date.now(), bookmarks: [] }), ...(body as Settings) }
      kept.set(m.uuid, next)
      return json(show(next))
    }
  }
  if (!k) return sorry('This machine is not protected.', 404)
  if (!what && method === 'DELETE') {
    kept.delete(m.uuid)
    return json(undefined, 204)
  }
  const from = Math.max(k.since, Date.now() - k.keepHours * H)
  const at = body?.at ? Date.parse(body.at) : Date.now()
  if (method === 'POST' && what !== 'undo' && at < from) return sorry('The journal does not go back that far.')
  if (what === 'bookmarks') {
    if (method === 'DELETE') {
      if (!k.bookmarks.some((b) => b.id === id)) return sorry('There is no such bookmark.', 404)
      k.bookmarks = k.bookmarks.filter((b) => b.id !== id)
      return json(undefined, 204)
    }
    const b = { id: `b${++seq}`, name: String(body?.name ?? ''), at: iso(at) }
    k.bookmarks = [...k.bookmarks, b]
    return json(b, 201)
  }
  if (what === 'run') return sorry('Not available in the demo: this needs a host that has failed.', 422)
  if (what === 'machine') {
    if (body.keepIdentity && !body.sourceOff) return sorry('Confirm that the original is off and will not start again.')
    if (w.machines.some((x) => x.name === body.name)) return sorry(`A machine named ${body.name} exists already.`)
    return json(job('journal-machine', `Make ${body.name} from an earlier moment`, 5000, () => add({ name: body.name, state: 'shutoff' })), 202)
  }
  if (what === 'back') {
    if (m.state === 'running') return sorry(`Shut ${m.name} down first.`)
    return json(job('journal-back', `Put ${m.name} back to an earlier moment`, 4000, () => { k.undo = { at: iso(Date.now()), moment: iso(at) } }), 202)
  }
  if (what === 'undo') {
    if (!k.undo) return sorry('There is nothing to undo.')
    if (m.state === 'running') return sorry(`Shut ${m.name} down first.`)
    k.undo = { at: iso(Date.now()), moment: k.undo.at }
    return json(undefined, 204)
  }
}
