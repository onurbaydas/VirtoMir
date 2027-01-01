// The demo's diagnosis, incidents and "what if", worked out from its made-up machines.
import type { Answer, Capacity, Death, Evidence, Fate, Finding, Incident, Msg, WhatIf } from '../diagnose'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const M = (t: string, v?: Record<string, string>): Msg => ({ t, v })
const ev = (t: string, value: string, v?: Record<string, string>): Evidence => ({ what: M(t, v), value })
const on = (m: w.DemoMachine) => m.state === 'running' && !m.template
const size = (mib: number) => `${(mib / 1024).toFixed(1)} GiB`
const reply = (x: Partial<Answer>): Answer => ({ state: x.causes?.length ? 'found' : 'nothing', causes: [], hints: [], changes: [], looked: [], missing: [], time: new Date().toISOString(), ...x })

function machine(m: w.DemoMachine): Answer {
  if (!on(m)) return reply({ state: 'off' })
  const looked = [ev('Processor use of the machine', `${m.cpu.toFixed(0)} %`), ev('Memory in use in the guest', `${(m.memUsedFrac * 100).toFixed(0)} %`)]
  const causes: Finding[] = []
  if (m.cpu >= 85 || m.profile === 'gpu')
    causes.push({ code: 'cpu-full', area: 'cpu', confidence: 82, cause: M('The machine uses all of its {n} vCPUs.', { n: String(m.vcpus) }), remedy: M('Give it more vCPUs, or find the program in it that uses them.'), evidence: [looked[0]], action: { kind: 'link', label: M('Open the settings'), href: `/machines/${m.uuid}#settings` } })
  if (m.memUsedFrac >= 0.9)
    causes.push({ code: 'mem-full', area: 'memory', confidence: 70, cause: M('The memory of the machine is full ({pct} %), so it has no room to cache and may swap.', { pct: (m.memUsedFrac * 100).toFixed(0) }), remedy: M('Give it more memory, or find the program in it that uses it.'), evidence: [looked[1]], action: { kind: 'link', label: M('Open the settings'), href: `/machines/${m.uuid}#settings` } })
  const hints: Finding[] = m.snapshots.length > 2
    ? [{ code: 'disk-chain', area: 'disk', confidence: 40, cause: M('Disk {disk} is read through {n} layers of snapshots.', { disk: 'vda', n: String(m.snapshots.length) }), remedy: M('Delete snapshots that are no longer needed; that joins the layers.'), evidence: [], action: { kind: 'link', label: M('Open the snapshots'), href: `/machines/${m.uuid}#snapshots` } }]
    : []
  return reply({ causes, hints, looked })
}

function hostAnswer(h: w.DemoHost): Answer {
  const mine = w.onHost(h.id).filter(on)
  const given = mine.reduce((n, m) => n + m.vcpus, 0)
  const pool = h.self ? w.pools.find((p) => p.capacityBytes && p.availableBytes / p.capacityBytes < 0.1) : undefined
  const pct = pool ? ((1 - pool.availableBytes / pool.capacityBytes) * 100).toFixed(0) : ''
  return reply({
    causes: pool ? [{ code: 'pool-full', area: 'disk', confidence: 60, cause: M('The storage pool {pool} is almost full ({pct} %): writing gets slow and then fails.', { pool: pool.name, pct }), remedy: M('Free space in the pool or make it bigger.'), evidence: [ev('Free', `${(pool.availableBytes / 1024 ** 3).toFixed(0)} GiB`)], action: { kind: 'link', label: M('Open the pool'), href: `/storage#${pool.name}` } }] : [],
    looked: [ev('vCPUs given to running machines', `${given} : ${h.info.cpus}`)],
  })
}

const incidentList = (): Incident[] =>
  w.alerts.map((a) => ({
    id: a.id, severity: a.severity, started: a.started, ended: a.resolved, confidence: 50,
    cause: M('A single alert; nothing else happened around it.'),
    root: { ...a, hostId: w.SELF.id, host: w.SELF.name }, alerts: [{ ...a, hostId: w.SELF.id, host: w.SELF.name }], changes: [],
  }))

const used = (id: string, gone: string[]) => w.onHost(id).filter((m) => on(m) && !gone.includes(m.uuid)).reduce((n, m) => n + m.memoryMiB, 0)

/** Places the protected machines of a host on the others, biggest first. */
function die(h: w.DemoHost, planned = false) {
  const guarded = new Set(w.haStatus().machines.map((m) => m.uuid))
  const mine = w.onHost(h.id).filter(on).sort((a, b) => b.memoryMiB - a.memoryMiB)
  const others = w.HOSTS.filter((x) => x.id !== h.id).map((x) => {
    const mem = Math.floor((x.info.memoryKiB ?? 0) / 1024)
    const free = Math.max(0, mem - used(x.id, []))
    return { id: x.id, name: x.name, memMiB: mem, freeNowMiB: free, freeMiB: free, arrive: 0 }
  })
  const stops: Fate[] = []
  const moves: Fate[] = []
  const noRoom: w.DemoMachine[] = []
  for (const m of mine) {
    const f = { uuid: m.uuid, name: m.name, host: h.name, memMiB: m.memoryMiB }
    if (m.gpu) stops.push({ ...f, why: M('It uses a device of its host.') })
    else if (m.container) stops.push({ ...f, why: M('It is a container, and those do not move while they run.') })
    else if (!planned && !guarded.has(m.uuid)) stops.push({ ...f, why: M('It is not protected by high availability.') })
    else {
      const to = others.filter((o) => o.freeMiB >= m.memoryMiB).sort((a, b) => b.freeMiB - a.freeMiB)[0]
      if (!to) {
        noRoom.push(m)
        stops.push({ ...f, why: M('No other host has {n} MiB of memory free.', { n: String(m.memoryMiB) }) })
      } else {
        to.freeMiB -= m.memoryMiB
        to.arrive++
        moves.push({ ...f, to: to.name, why: planned ? M('Is moved there while it runs.') : M('Is started again there after a short outage.') })
      }
    }
  }
  return { mine, others, stops, moves, noRoom }
}

const counted = (stops: number, moves: number): Msg =>
  !stops && !moves ? M('No running machine is affected.')
  : !stops ? M('All {n} running machines go on: the other hosts have room for them.', { n: String(moves) })
  : !moves ? M('{n} running machines stop.', { n: String(stops) })
  : M('{stops} running machines stop, {moves} go on elsewhere.', { stops: String(stops), moves: String(moves) })

function whatIf(self: w.DemoHost, q: URLSearchParams) {
  const kind = q.get('kind') as WhatIf['kind']
  const h = q.get('host') ? w.HOSTS.find((x) => x.id === q.get('host')) : self
  const name = q.get('name') ?? ''
  const planned = q.get('planned') === 'true'
  const off = h ? w.onHost(h.id).filter((m) => !on(m) && !m.template) : []
  if (!h) return json({ error: 'not found' }, 404)
  const res: WhatIf = { kind, host: h.id, name, planned, summary: M(''), stops: [], moves: [], cut: [], off: [], hosts: [], services: [], backups: [], advice: [], silent: [] }
  if (kind === 'host') {
    const d = die(h, planned)
    const left = w.HOSTS.length // the witness votes too
    Object.assign(res, { stops: d.stops, moves: d.moves, hosts: d.others, off: off.map((m) => m.name), summary: counted(d.stops.length, d.moves.length), quorum: { votes: left, total: left + 1, need: Math.floor((left + 1) / 2) + 1, kept: true } })
    const open = d.stops.filter((f) => f.why.t === 'It is not protected by high availability.').length
    if (open) res.advice.push(M('Protect the important machines with high availability: {n} of them are not.', { n: String(open) }))
  } else if (kind === 'pool') {
    if (!w.pools.some((p) => p.name === name)) return json({ error: 'not found' }, 404)
    const hit = name === 'default' ? w.onHost(h.id) : []
    res.stops = hit.filter(on).map((m) => ({ uuid: m.uuid, name: m.name, host: h.name, memMiB: m.memoryMiB, why: M('A disk of it is in the pool: it stops at its next write.') }))
    res.off = hit.filter((m) => off.includes(m)).map((m) => m.name)
    res.summary = counted(res.stops.length, 0)
  } else if (kind === 'network') {
    if (!w.networks.some((n) => n.name === name)) return json({ error: 'not found' }, 404)
    res.cut = w.onHost(h.id).filter((m) => on(m) && m.network === name).map((m) => ({ uuid: m.uuid, name: m.name, host: h.name, memMiB: m.memoryMiB, why: M('It keeps running but nobody reaches it: this is its only network.') }))
    res.summary = res.cut.length ? M('{n} running machines lose this network; none of them stops.', { n: String(res.cut.length) }) : M('No running machine is affected.')
  } else return json({ error: 'not found' }, 404)
  return json(res)
}

function capacity(): Capacity {
  const hosts: Death[] = w.HOSTS.map((h) => {
    const d = die(h, true)
    const short = d.noRoom.reduce((n, m) => n + m.memoryMiB, 0)
    const stay = d.stops.filter((f) => !d.noRoom.some((m) => m.uuid === f.uuid))
    return { hostId: h.id, host: h.name, fits: !short, shortMiB: short, noRoom: d.noRoom.map((m) => m.name), machines: d.mine.length - stay.length, memMiB: d.mine.reduce((n, m) => n + m.memoryMiB, 0) - stay.reduce((n, f) => n + f.memMiB, 0), stay }
  }).sort((a, b) => b.shortMiB - a.shortMiB || b.memMiB - a.memMiB)
  const bad = hosts[0].fits ? undefined : hosts[0]
  return {
    enough: !bad, hosts, silent: [],
    summary: bad ? M('No: when {host} dies, {size} of memory are missing on the others.', { host: bad.host, size: size(bad.shortMiB) }) : M('Yes: when any one host dies, the others have the memory for its machines.'),
  }
}

/** Answers the routes of internal/api/diagnose.go; undefined when the path is not one of them. */
export function diagnoseDemo(host: w.DemoHost, method: string, parts: string[], q: URLSearchParams) {
  if (method !== 'GET') return undefined
  switch (parts.join('/')) {
    case 'host/diagnosis': return json(hostAnswer(host))
    case 'incidents': return json({ incidents: incidentList(), silent: [] })
    case 'whatif': return whatIf(host, q)
    case 'whatif/capacity': return json(capacity())
  }
  if (parts[0] === 'domains' && parts[2] === 'diagnosis' && parts.length === 3) {
    const m = w.byUUID(parts[1])
    return m ? json(machine(m)) : json({ error: 'not found' }, 404)
  }
  return undefined
}
