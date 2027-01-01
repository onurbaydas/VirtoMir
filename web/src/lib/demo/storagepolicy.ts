// The demo's storage rules and encrypted disks: judges the demo machines like
// internal/storagepolicy, and answers 422 where only a real host can.
import type { Assignment, BackupKeys, DiskCrypt, DiskKey, DiskPlace, Move, PoolFacts, Rule, RulesView, Settings, StorageEvent, Verdict, Violation } from '../storagepolicy'
import type { Job } from '../api'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const no = (error: string, status = 409) => json({ error }, status)
const done = { status: 204, body: '', type: '' }
const DAY = 86400_000
const ago = (ms: number) => new Date(Date.now() - ms).toISOString()

type StartJob = (kind: string, title: string, ms: number, done?: () => string | void) => Job
const plainJob: StartJob = (kind, title) => ({ id: 'demo', kind, title, state: 'succeeded', started: new Date().toISOString() }) as Job

interface State {
  rules: Rule[]
  assigned: Assignment[]
  settings: Settings
  limits: Record<string, number>
  pool: Record<string, string>
  keys: DiskKey[]
  disk: Record<string, { keyId?: string; old?: DiskCrypt['old'] }>
  events: StorageEvent[]
}
let s: State

const machines = () => w.onHost(w.SELF.id).filter((m) => !m.template)
const target = (m: w.DemoMachine) => (m.os === 'windows' ? 'sda' : 'vda')
const id = (machine: string, t: string) => machine + '/' + t

function key(m: w.DemoMachine, n: number, saved: boolean): DiskKey {
  return {
    id: `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`, use: 'disk', machine: m.uuid, machineName: m.name, target: target(m), state: 'active', service: 'builtin', serviceName: 'This host',
    created: ago(40 * DAY), changed: ago(40 * DAY), exported: saved ? ago(39 * DAY) : undefined, unfinished: false, oldVersions: 0,
  }
}

export function resetRulesDemo() {
  const ms = machines()
  const k = key(ms[0], 1, true)
  s = {
    rules: [
      { id: 'protected', name: 'Protected', copies: 2, encrypted: true },
      { id: 'fair', name: 'Fair share', maxIops: 2000, maxMBps: 200 },
    ],
    assigned: [
      { machine: ms[0].uuid, rule: 'protected' },
      { machine: ms[1].uuid, rule: 'fair' },
    ],
    settings: {
      tiering: { mode: 'propose', days: 7, hotIops: 200, coldIops: 10, from: 1, to: 5, perNight: 3, restDays: 7 },
      noisy: { mode: 'propose', slowMs: 20, factor: 3, seconds: 60, minutes: 10 },
      copies: { default: 2, 'nas-nfs': 2 },
    },
    limits: {}, pool: {}, keys: [k], disk: { [id(ms[0].uuid, target(ms[0]))]: { keyId: k.id } },
    events: [{ time: ago(5 * 3600_000), kind: 'proposal', name: ms[1].name, target: target(ms[1]), text: `Other disks in default waited 74 ms instead of 3 ms while ${ms[1].name} ${target(ms[1])} did 82 % of the pool's work (6400 IOPS, 310 MB/s). Limiting it for a while would help them.` }],
  }
}
resetRulesDemo()

function places(): DiskPlace[] {
  return machines().map((m) => {
    const t = target(m)
    const at = id(m.uuid, t)
    return {
      machine: m.uuid, name: m.name, running: m.state !== 'shutoff', target: t, path: `/var/lib/libvirt/images/${m.name}.qcow2`, pool: s.pool[at] ?? 'default', format: 'qcow2',
      keyId: s.disk[at]?.keyId, capacityBytes: m.diskGiB * 2 ** 30, iotune: s.limits[at] ? { totalIopsSec: s.limits[at], totalBytesSec: 200e6 } : undefined,
    }
  })
}

const facts = (): PoolFacts[] =>
  w.pools.map((p) => ({ name: p.name, type: p.type, tier: w.storageTiers[p.name], copies: s.settings.copies[p.name] ?? 0, availableBytes: p.availableBytes, files: ['dir', 'fs', 'netfs'].includes(p.type), active: p.active }))

function judge(): Verdict[] {
  const pools = facts()
  return places().flatMap((d) => {
    const a = s.assigned.find((x) => x.machine === d.machine && x.target === d.target) ?? s.assigned.find((x) => x.machine === d.machine && !x.target)
    const r = s.rules.find((x) => x.id === a?.rule)
    if (!r) return []
    const here = pools.find((p) => p.name === d.pool)
    const out: Violation[] = []
    const better = pools.find((p) => p.name !== d.pool && p.files && p.active && (!r.pools?.length || r.pools.includes(p.name)) && (!r.tier || p.tier === r.tier) && p.copies >= (r.copies ?? 0))
    const move = (kind: Violation['kind']) => out.push({ kind, text: kind, ...(better ? { fix: { action: 'move' as const, pool: better.name } } : { hint: 'none' }) })
    if (r.pools?.length && !r.pools.includes(d.pool)) move('pool')
    if (r.tier && here?.tier !== r.tier) move('tier')
    if ((r.copies ?? 0) > 1 && !here?.copies) out.push({ kind: 'unknown', text: 'unknown' })
    else if ((r.copies ?? 0) > (here?.copies ?? 0)) move('copies')
    const iops = d.iotune?.totalIopsSec ?? 0
    if ((r.maxIops && (!iops || iops > r.maxIops)) || (r.maxMBps && !d.iotune?.totalBytesSec)) out.push({ kind: 'limit', text: 'limit', fix: { action: 'limit' } })
    if (r.minIops && iops && iops < r.minIops) out.push({ kind: 'minimum', text: 'minimum', fix: { action: 'limit' } })
    if (r.encrypted && !d.keyId) out.push({ kind: 'encryption', text: 'encryption', fix: { action: 'encrypt', off: true } })
    return [{ ...d, rule: r.id, ruleName: r.name, violations: out }]
  })
}

function moves(): Move[] {
  const idle = places().find((d) => d.pool === 'default' && d.machine !== machines()[0].uuid && d.machine !== machines()[1].uuid)
  return idle ? [{ machine: idle.machine, name: idle.name, target: idle.target, from: 'default', to: 'nas-nfs', tier: 'hdd', reason: '', heat: { average: 2, peak: 41, covered: 0.98 } }] : []
}

const view = (): RulesView => ({ rules: s.rules, assignments: s.assigned, settings: s.settings, pools: facts(), disks: places(), verdicts: judge(), moves: moves(), limits: [], events: s.events })
const REAL = 'This needs a real host: the demo keeps no keys.'

/** Answers storage/rules…, disk-keys… and domains/<uuid>/encryption…; undefined for the rest. */
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export function rulesDemo(method: string, parts: string[], body?: any, job: StartJob = plainJob) {
  const [a, b, c, d, e] = parts
  if (a === 'storage' && b === 'rules') {
    if (method === 'GET') return json(view())
    if (method === 'POST') {
      const r = { ...body, id: 'r' + Date.now() }
      s.rules.push(r)
      return json(r)
    }
    const i = s.rules.findIndex((r) => r.id === c)
    if (i < 0) return no('no such storage rule', 404)
    if (method === 'DELETE') {
      s.rules.splice(i, 1)
      s.assigned = s.assigned.filter((x) => x.rule !== c)
      return done
    }
    return json((s.rules[i] = { ...body, id: c }))
  }
  if (a === 'storage' && b === 'rules-assigned') {
    s.assigned = s.assigned.filter((x) => x.machine !== body.machine || (x.target ?? '') !== (body.target ?? ''))
    if (body.rule) s.assigned.push(body)
    return done
  }
  if (a === 'storage' && b === 'rules-settings') return json((s.settings = body))
  if (a === 'storage' && b === 'rules-limits') return no('this disk has no temporary limit', 422)
  if (a === 'storage' && (b === 'rules-fix' || b === 'rules-move')) {
    const at = id(body.machine, body.target)
    const v = judge().find((x) => id(x.machine, x.target) === at)
    const fix = b === 'rules-move' ? { action: 'move', pool: moves().find((m) => id(m.machine, m.target) === at)?.to } : v?.violations?.find((x) => x.kind === body.kind)?.fix
    if (fix?.action === 'limit') {
      s.limits[at] = s.rules.find((r) => r.id === v!.rule)?.maxIops ?? 2000
      return done
    }
    if (fix?.action !== 'move' || !fix.pool) return no('there is nothing to correct there any more')
    const to = fix.pool
    return json(job('disk-move', `Move ${body.target} to ${to}`, 4000, () => ((s.pool[at] = to), to)), 202)
  }
  if (a === 'disk-keys') {
    if (!b) return json({ keys: s.keys, services: [{ id: 'builtin', name: 'This host', kind: 'builtin' }] })
    if (b === 'backups') {
      const out: BackupKeys[] = s.keys.filter((k) => k.state !== 'destroyed').map((k) => ({ id: k.machineName + '/demo', domain: k.machineName, created: ago(DAY), missing: false, unsaved: !k.exported }))
      return json({ backups: out })
    }
    const k = s.keys.find((x) => x.id === c)
    if (b !== 'keys' || !k) return no(REAL, 422)
    const on = places().find((p) => p.keyId === k.id)?.running
    if (method === 'PUT' && typeof body.locked === 'boolean') {
      k.state = body.locked ? 'locked' : 'active'
      return done
    }
    if (d === 'renew') {
      if (on) return no(`shut ${k.machineName} down first: the key is only changed while the machine is off`)
      Object.assign(k, { changed: new Date().toISOString(), exported: undefined, oldVersions: k.oldVersions + 1 })
      return json(job('disk-key', `Change the key of ${k.machineName} ${k.target}`, 3000), 202)
    }
    if (d === 'drop-old') {
      k.oldVersions = 0
      return done
    }
    if (d === 'destroy') {
      if (body?.name !== k.machineName) return no("type the machine's name to destroy the key of its disk", 422)
      if (on) return no(`${k.machineName} is running from this disk; shut it down first`)
      k.state = 'destroyed'
      return done
    }
    return no(REAL, 422)
  }
  if (a === 'domains' && c === 'encryption') {
    const m = w.byUUID(b)
    if (!m) return no('no such machine', 404)
    const p: DiskPlace = places().find((x) => x.machine === b) ?? { machine: b, name: m.name, running: m.state !== 'shutoff', target: target(m), path: `/var/lib/libvirt/images/${m.name}.qcow2`, pool: 'default', format: 'qcow2', capacityBytes: m.diskGiB * 2 ** 30 }
    const at = id(b, p.target)
    const now = (s.disk[at] ??= {})
    const k = s.keys.find((x) => x.id === now.keyId)
    if (method === 'GET') return json({ disks: [{ ...p, keyId: now.keyId, key: k, old: now.old ? { ...now.old, started: now.old.started || p.running } : undefined }], services: [{ id: 'builtin', name: 'This host', kind: 'builtin' }] })
    if (e === 'undo') {
      if (p.running) return no(`Shut ${m.name} down first: its disk is only changed while the machine is off.`)
      s.disk[at] = { keyId: now.old?.keyId }
      return done
    }
    if (method === 'DELETE') {
      if (!now.old?.started && !p.running) return no('start the machine first: the earlier image is kept until it has run from the new one')
      now.old = undefined
      return done
    }
    if (p.running) return no(`shut ${m.name} down first: its disk is only rewritten while the machine is off`)
    if (now.old) return no('the image from before the last change is still kept; delete it or go back to it first')
    const old = { path: p.path, new: p.path.replace('.qcow2', body.encrypt ? '-luks.qcow2' : '-plain.qcow2'), made: new Date().toISOString(), started: false, keyId: now.keyId }
    if (body.encrypt) {
      const fresh = { ...key(m, s.keys.length + 1, false), created: new Date().toISOString(), changed: new Date().toISOString() }
      s.keys.push(fresh)
      s.disk[at] = { keyId: fresh.id, old }
    } else s.disk[at] = { old }
    return json(job('disk-encryption', `${body.encrypt ? 'Encrypt' : 'Decrypt'} ${m.name} ${p.target}`, 5000), 202)
  }
  return undefined
}
