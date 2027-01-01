// The demo's hardware health, evacuation and application checks.
import type { Job } from '../api'
import { missing, type AppChecks, type Finding, type HostPower, type Reading, type Watch } from '../resilience'
import { demoEnergy } from './energy'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const H = 3600_000
const auto = new Set<string>()
const watches = new Map<string, Watch>()
let looked = Date.now() - 6 * 60_000

const readings: Reading[] = [
  { part: 'disk', device: 'S4EVNX0R1', name: 'Disk sdb (EX-SSD 1.9 TB)', metric: 'reallocated', value: 41, counter: true },
  { part: 'disk', device: 'S4EVNX0R1', name: 'Disk sdb (EX-SSD 1.9 TB)', metric: 'temperature', value: 38, limit: 70 },
  { part: 'disk', device: 'S4EVNX0R0', name: 'Disk sda (EX-SSD 1.9 TB)', metric: 'wear', value: 23, limit: 100 },
  { part: 'disk', device: 'S4EVNX0R0', name: 'Disk sda (EX-SSD 1.9 TB)', metric: 'temperature', value: 36, limit: 70 },
  { part: 'memory', device: 'mc0/dimm3', name: 'DIMM_B2', metric: 'corrected', value: 2, counter: true },
  { part: 'cooling', device: 'FAN3', name: 'FAN3', metric: 'fan', value: 5400 },
  { part: 'cooling', device: 'CPU1 Temp', name: 'CPU1 Temp', metric: 'temperature', value: 61, limit: 92 },
]
const findings = (): Finding[] => [
  { id: 'disk/S4EVNX0R1/reallocated', part: 'disk', name: readings[0].name, urgency: 'weeks', hostAtRisk: false, key: 'disk/S4EVNX0R1/reallocated', since: new Date(Date.now() - 52 * H).toISOString(),
    text: `${readings[0].name} replaced 12 bad sectors in the last 7 days (41 in all): plan its replacement.` },
  { id: 'memory/mc0/dimm3/corrected', part: 'memory', name: 'DIMM_B2', urgency: 'watch', hostAtRisk: false, key: 'memory/mc0/dimm3/corrected', since: new Date(Date.now() - 200 * H).toISOString(),
    text: 'Memory module DIMM_B2 had 2 corrected errors in the last 30 days; ECC repaired all of them.' },
]

const view = (host: string) => ({
  at: new Date(looked).toISOString(), readings, findings: findings(), settings: { autoEvacuate: auto.has(host) }, clustered: true,
  sources: [
    { name: 'SMART', ok: true }, { name: 'ECC memory', ok: true },
    { name: 'IPMI', ok: false, note: 'ipmitool is not installed', package: 'ipmitool' },
  ],
})

function history(key: string) {
  const r = readings.find((x) => `${x.part}/${x.device}/${x.metric}` === key)
  if (!r) return json({ error: 'nothing is known about this part' }, 404)
  const n = 60
  return json({ points: Array.from({ length: n }, (_, i) => ({
    t: new Date(Date.now() - (n - 1 - i) * 12 * H).toISOString(),
    v: r.counter ? Math.round(r.value * Math.min(1, (i / (n - 1)) ** 3 + (r.value > 10 ? 0.6 : 0))) : i === n - 1 ? r.value : Math.round(r.value * (1 + Math.sin(i / 2) * 0.04)),
  })) })
}

function evacuation(host: string) {
  const targets = w.HOSTS.filter((h) => h.id !== host)
  const moves = w.onHost(host).filter((m) => m.state === 'running' && !m.container)
    .map((m, i) => ({ vmUuid: m.uuid, vmName: m.name, targetHostId: targets[i % targets.length].id, targetHostName: targets[i % targets.length].name, memKiB: m.memoryMiB * 1024 }))
  const stays = w.onHost(host).filter((m) => m.state === 'running' && m.container).map((m) => `${m.name} is a container; containers cannot move while they run`)
  return { moves, stays, problems: [] }
}

const sleeping = new Map<string, string>() // host → since
const power = { auto: false, gather: false, idleMinutes: 60, may: new Set<string>(), proven: new Set<string>() }
function hostPower(host: string): HostPower {
  const lead = w.HOSTS.map((h) => h.id).filter((id) => !sleeping.has(id)).sort()[0]
  return {
    clustered: true, auto: power.auto, gather: power.gather, idleMinutes: power.idleMinutes,
    hosts: w.HOSTS.map((h, i) => {
      const on = w.onHost(h.id).filter((m) => m.state !== 'shutoff')
      const n = on.length
      const asleep = sleeping.has(h.id)
      return {
        id: h.id, name: h.name, self: h.id === host, awake: !asleep, asleep, since: sleeping.get(h.id), by: asleep ? 'demo' : undefined, maySleep: power.may.has(h.id), proven: power.proven.has(h.id),
        stays: h.id === lead, ways: i === 1 ? ['Wake-on-LAN (eno1)'] : ['BMC', 'Wake-on-LAN (eno1)'], blockers: !asleep && n ? [n === 1 ? 'a machine runs on it' : `${n} machines run on it`] : [],
        canEmpty: !asleep && n > 0 && !on.some((m) => m.container) && w.HOSTS.some((x) => x.id !== h.id && !sleeping.has(x.id)),
      }
    }),
  }
}

function checksOf(uuid: string): AppChecks {
  const x = watches.get(uuid)
  if (!x) return { watch: null, state: null, clustered: true }
  const names = x.checks.map((c) => (c.kind === 'tcp' ? `port ${c.port}` : c.kind === 'http' ? `${c.tls ? 'https' : 'http'} port ${c.port} ${c.path}` : `${c.kind} ${c.name}`))
  return {
    watch: { ...x, uuid }, clustered: true,
    state: x.enabled ? { health: 'ok', at: new Date().toISOString(), fails: 0, tried: [], gaveUp: false, results: names.map((check) => ({ check, ok: true, unknown: false })) } : null,
  }
}

/** Answers /resilience/… and /domains/<uuid>/app-checks; undefined: not one of these. */
export function resilienceDemo(method: string, parts: string[], q: URLSearchParams, body: any, host: string, startJob: (kind: string, title: string, ms: number, done?: () => string | void) => Job) {
  if (parts[0] === 'domains' && parts[2] === 'app-checks') {
    if (method === 'DELETE') {
      watches.delete(parts[1])
      return { status: 204, body: '', type: 'application/json' }
    }
    if (method === 'PUT') {
      if (missing(body)) return json({ error: 'these checks are not complete' }, 422)
      watches.set(parts[1], body)
    }
    return json(checksOf(parts[1]))
  }
  if (parts[0] !== 'resilience') return undefined
  const what = parts.slice(1).join('/')
  if (what === 'health' && method === 'GET') return json(view(host))
  if (what === 'health/look' && method === 'POST') {
    looked = Date.now()
    return json(view(host))
  }
  if (what === 'health/settings' && method === 'PUT') {
    if (body?.autoEvacuate) auto.add(host)
    else auto.delete(host)
    return json(view(host))
  }
  if (what === 'health/history') return history(q.get('key') ?? '')
  if (parts[1] === 'energy') return demoEnergy(method, parts, q, body, host)
  if (what === 'evacuation') {
    const plan = evacuation(host)
    if (method === 'GET') return json(plan)
    if (!plan.moves.length) return json({ error: 'no running machine can be moved away from this host' }, 409)
    return json(startJob('evacuate', 'Empty this host', 4000, () => {
      for (const m of plan.moves) {
        const vm = w.byUUID(m.vmUuid)
        if (vm) vm.host = m.targetHostId
      }
    }), 202)
  }
  if (what === 'power') {
    if (method === 'PUT') {
      const m = Number(body?.idleMinutes) || 60
      if (m < 15 || m > 7 * 24 * 60) return json({ error: 'a host has to be idle for at least 15 minutes and at most a week before it is switched off' }, 422)
      Object.assign(power, { auto: !!body?.auto, gather: !!body?.gather, idleMinutes: m, may: new Set<string>(body?.maySleep ?? []) })
    }
    return json(hostPower(host))
  }
  if (parts[1] === 'power' && parts[3] && method === 'POST') {
    const h = hostPower(host).hosts.find((x) => x.id === parts[2])
    if (!h) return json({ error: 'no such member of this cluster' }, 404)
    if (parts[3] === 'sleep' && body?.empty) {
      if (!h.canEmpty) return json({ error: `${h.name} stays on: ${h.blockers[0] ?? 'no machine runs on it: switch it off'}` }, 409)
      const to = w.HOSTS.find((x) => x.id !== h.id && !sleeping.has(x.id))!
      return json({
        ok: true,
        job: startJob('empty-host', `Empty ${h.name} and switch it off`, 5000, () => {
          for (const m of w.onHost(h.id)) if (m.state !== 'shutoff') m.host = to.id
          sleeping.set(h.id, new Date().toISOString())
        }),
      }, 202)
    }
    if (parts[3] === 'sleep') {
      if (h.asleep || h.blockers.length) return json({ error: `${h.name} stays on: ${h.blockers[0] ?? 'it is off already'}` }, 409)
      sleeping.set(h.id, new Date().toISOString())
      return json({ ok: true }, 202)
    }
    if (!h.asleep) return json({ error: `${h.name} is on` }, 409)
    return json(startJob('wake-host', `Switch ${h.name} on`, 5000, () => {
      sleeping.delete(h.id)
      power.proven.add(h.id)
    }), 202)
  }
  if (what === 'apps') return json({ machines: Object.fromEntries([...watches.keys()].map((id) => [id, checksOf(id).state]).filter(([, s]) => s)) })
  return json({ error: 'not found' }, 404)
}
