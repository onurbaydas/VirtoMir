// The demo's desktop pools, kept in the page per host.
import type { DesktopPool, MyDesktop, PoolDesktop, PoolWish } from '../desktops'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const empty = { status: 204, body: '', type: 'application/json' }
const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString()
const ME = 'demo'
type Kept = Omit<DesktopPool, 'templateName' | 'object'>
const states = new Map<string, Kept[]>()
const templates = (host: string) => w.machines.filter((v) => v.template && v.host === host)
/** Desktops in the demo have no machine of their own: their screen is the one of this machine. */
const screenOf = (host: string) => w.machines.find((v) => v.host === host && v.state === 'running')?.uuid ?? ''

function of(host: string): Kept[] {
  let s = states.get(host)
  if (!s) {
    const t = templates(host)[0]
    const d = (pool: string, n: number, user?: string, seen = 0): PoolDesktop => ({ uuid: `${pool}-${n}`, name: `${pool}-${n}`, user, since: user ? ago(seen + 300) : undefined, seen: user ? ago(seen) : undefined })
    s = t ? [
      { id: 'office', name: 'Office', kind: 'personal', template: t.uuid, max: 12, ready: 2, vcpus: 2, memoryMiB: 4096, idleMinutes: 60, desktops: [d('office', 1, 'ayse', 2), d('office', 2, 'mehmet', 45), d('office', 3, ME, 200), d('office', 4), d('office', 5)] },
      { id: 'training', name: 'Training room', kind: 'fresh', template: t.uuid, max: 8, ready: 2, vcpus: 0, memoryMiB: 0, idleMinutes: 30, desktops: [d('training', 1), d('training', 2)] },
    ] : []
    states.set(host, s)
  }
  return s
}
/** The pool makes the next desktop by itself. */
function fill(p: Kept) {
  while (p.desktops.length < p.max && p.desktops.filter((d) => !d.user).length < p.ready) make(p)
}
function make(p: Kept, user?: string): PoolDesktop {
  let n = 1
  while (p.desktops.some((d) => d.name === `${p.id}-${n}`)) n++
  const d: PoolDesktop = { uuid: `${p.id}-${n}`, name: `${p.id}-${n}`, user, since: user && ago(0), seen: user && ago(0) }
  p.desktops.push(d)
  return d
}

export function desktopsDemo(host: string, method: string, parts: string[], body: any, job: (kind: string, title: string, ms: number, done?: () => string | void) => unknown) {
  const s = of(host)
  const id = decodeURIComponent(parts[2] ?? '')
  const p = s.find((x) => x.id === id)
  if (parts[1] === 'pools') {
    if (method === 'GET') return json({ pools: s.map((x) => ({ ...x, templateName: w.machines.find((v) => v.uuid === x.template)?.name ?? '', object: { kind: 'desktops', id: `${host}:${x.id}`, name: x.name } })) })
    if (method === 'DELETE') return p ? json(job('desktops', `Delete the desktops of ${p.name}`, 2000, () => void s.splice(s.indexOf(p), 1)), 202) : json({ error: 'no such pool' }, 404)
    const b = body as PoolWish
    if (!templates(host).some((v) => v.uuid === b.template)) return json({ error: 'choose a template' }, 422)
    if (b.ready > b.max) return json({ error: `between 0 and ${b.max} desktops can wait ready` }, 422)
    if (method === 'POST' && s.some((x) => x.id === b.id)) return json({ error: `a pool ${b.id} is there already` }, 409)
    if (method === 'PUT' && !p) return json({ error: 'no such pool' }, 404)
    const kept = p ?? { ...b, desktops: [] }
    Object.assign(kept, b, { id: kept.id })
    if (!p) s.push(kept)
    fill(kept)
    return json(b, p ? 200 : 201)
  }
  if (parts[1] === 'machines') {
    for (const x of s) {
      x.desktops = x.desktops.filter((d) => d.uuid !== id)
      fill(x)
    }
    return empty
  }
  if (!id) {
    return json({ desktops: s.map((x): MyDesktop => {
      const d = x.desktops.find((y) => y.user === ME)
      return { pool: x.id, name: x.name, kind: x.kind, uuid: d && screenOf(host), running: !!d, addresses: d ? ['192.168.10.57'] : [], idleMinutes: x.idleMinutes, full: !d && x.desktops.length >= x.max && x.desktops.every((y) => y.user) }
    }) })
  }
  if (!p) return json({ error: 'no such pool' }, 404)
  const mine = p.desktops.find((d) => d.user === ME)
  if (method === 'POST' && !parts[3]) {
    let d = mine ?? p.desktops.find((y) => !y.user)
    if (!d && p.desktops.length >= p.max) return json({ error: `all ${p.max} desktops of ${p.name} are in use` }, 409)
    d ??= make(p, ME)
    Object.assign(d, { user: ME, since: d.since ?? ago(0), seen: ago(0) })
    fill(p)
    return json({ uuid: screenOf(host), name: d.name })
  }
  if (!mine) return json({ error: 'no such desktop' }, 404)
  if (method === 'DELETE') {
    if (p.kind === 'personal') return json({ error: 'a personal desktop is deleted by an admin' }, 409)
    p.desktops = p.desktops.filter((d) => d !== mine)
    fill(p)
  }
  return empty
}
