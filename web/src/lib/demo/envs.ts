// The demo's environments: copies and trials change their state like internal/envs, nothing else
// of the demo is touched. Webhooks need a real host.
import type { Job } from '../api'
import type { EnvCopy, Environment, Outcome, Trial } from '../envs'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: v === undefined ? '' : JSON.stringify(v), type: 'application/json' })
const sorry = (error: string, status = 409) => json({ error }, status)
const at = (min: number) => new Date(Date.now() + min * 60e3).toISOString()
let seq = 0
const id = () => (0xd0000000 + ++seq).toString(16)
type Start = (kind: string, title: string, ms: number, done?: () => string | void) => Job
const noJob: Start = (kind, title) => ({ id: 'job-demo', kind, title, state: 'running', started: new Date().toISOString() })

const web = w.machines.find((m) => m.name === 'ci-runner-03')!
const others = ['db-01'].flatMap((n) => w.machines.find((m) => m.name === n) ?? [])
const envs: Environment[] = [
  {
    id: 'e0000001', name: 'Shop tests', description: 'The test server and its database', created: at(-60 * 24 * 20), createdBy: 'demo', operators: true,
    members: [...others.map((m) => ({ machine: m.uuid, name: m.name, group: 0, checks: [{ kind: 'agent' as const }] })), { machine: web.uuid, name: web.name, group: 1, checks: [{ kind: 'http' as const, port: 80 }] }],
    limits: { maxCopies: 3, perUser: 2, maxHours: 72 },
    hook: { enabled: true, provider: 'github', repo: 'example/shop', branches: 'feature/*', hours: 24, linked: true, internet: false },
  },
]
const secrets: Record<string, boolean> = { e0000001: true }

function copyOf(e: Environment, o: Partial<EnvCopy>): EnvCopy {
  const cid = id()
  const name = o.name || `${e.name.toLowerCase().replace(/[^a-z0-9]+/g, '-')}-${cid.slice(-4)}`
  return {
    id: cid, environment: e.id, environmentName: e.name, purpose: 'copy', owner: 'demo', state: 'ready', created: at(0), point: at(0), expires: at(60 * 8), linked: true, internet: false,
    networks: [{ source: 'network:default', name: `env-${cid}-0`, bridge: `vmb${cid}n0`, gateway: '192.168.122.1/24' }], forwards: [],
    log: [{ at: at(0), text: 'Making the isolated networks…' }, { at: at(0), text: 'Copying the machines…' }, { at: at(0), text: 'The copy stands.' }], ...o, name,
    machines: e.members.map((m) => {
      const src = w.byUUID(m.machine)
      return { source: m.machine, sourceName: m.name, uuid: '', name: `${name}-${m.name}`, group: m.group, how: 'reflink', frozen: true, nics: [{ mac: src?.mac ?? '', segment: 0, address: src?.ip }] }
    }),
    checks: e.members.flatMap((m) => (m.checks ?? []).map((c) => ({ machine: m.name, check: c.kind === 'http' ? `http on port ${c.port}/` : 'the system answers', ok: true, ms: 900 }))),
  }
}
let copies: EnvCopy[] = [
  copyOf(envs[0], { name: 'feature-new-basket-4c1e', purpose: 'branch', owner: 'webhook', branch: 'feature/new-basket', commit: '4c1e0a9d5b2f7733aa10c2b94d5e6f7081920a3b', repo: 'example/shop', created: at(-180), point: at(-180), expires: at(60 * 21), forwards: [{ machine: web.uuid, port: 80, hostPort: 21000, address: web.ip ?? '192.168.122.11' }] }),
]
const outcome = (by?: string): Outcome => ({
  finished: at(0), by, output: 'The following packages will be upgraded:\n  nginx openssl libssl3\n3 upgraded, 0 newly installed, 0 to remove.', compared: true, problems: [],
  before: [{ machine: web.name, check: 'http on port 80/', ok: true, detail: '200 OK', ms: 12 }], after: [{ machine: web.name, check: 'http on port 80/', ok: true, detail: '200 OK', ms: 14 }],
  diff: [{ kind: 'package', name: 'libssl3', before: '3.5.1-1', after: '3.5.4-1' }, { kind: 'package', name: 'nginx', before: '1.26.3-3', after: '1.26.3-5' }, { kind: 'package', name: 'openssl', before: '3.5.1-1', after: '3.5.4-1' }],
})
let trials: Trial[] = [
  { id: 'f0000001', machine: web.uuid, machineName: web.name, change: { kind: 'packages', restart: true }, checks: [{ kind: 'http', port: 80 }], hours: 24, linked: true, owner: 'demo', created: at(-50), state: 'passed', tried: { ...outcome(), finished: at(-40) } },
]

// eslint-disable-next-line @typescript-eslint/no-explicit-any
export function envsDemo(method: string, parts: string[], body: any, job: Start = noJob) {
  const [what, key, sub, extra] = parts
  if (what === 'env-hooks') return sorry('Not available in the demo: this needs a real host.', 422)
  if (what === 'envs') {
    if (method === 'GET') return json({ environments: envs, copies, trials, secrets })
    const e = envs.find((x) => x.id === key)
    if (method === 'POST' && !key) {
      if (envs.some((x) => x.name === body.name)) return sorry(`an environment named ${body.name} exists already`)
      const made = { ...body, id: id(), created: at(0), createdBy: 'demo' }
      envs.push(made)
      return json(made)
    }
    if (!e) return sorry('not found', 404)
    if (method === 'PUT') return json(Object.assign(e, body, { id: e.id }))
    if (method === 'DELETE') {
      if (copies.some((c) => c.environment === key && c.state !== 'failed')) return sorry('this environment still has copies; delete them first')
      envs.splice(envs.indexOf(e), 1)
      return json(undefined, 204)
    }
    if (sub === 'secret') {
      secrets[key] = true
      return json({ secret: 'demo'.repeat(16), path: `/api/v1/env-hooks/${key}` })
    }
    if (sub === 'copies') {
      if (body.hours > (e.limits.maxHours || 168)) return sorry(`a copy of this environment lives at most ${e.limits.maxHours || 168} hours`, 422)
      if (copies.filter((c) => c.environment === key).length >= (e.limits.maxCopies || 3)) return sorry(`this environment has ${e.limits.maxCopies || 3} copies already, which is its limit`)
      const c = copyOf(e, { name: body.name, linked: body.linked, internet: body.internet, state: 'creating', expires: body.hours ? at(body.hours * 60) : undefined })
      const done = { checks: c.checks, log: c.log }
      Object.assign(c, { checks: [], log: c.log.slice(0, 2) })
      copies = [c, ...copies]
      return json({ copy: c, job: job('environment', `Copy ${e.name} to ${c.name}`, 5000, () => void Object.assign(c, done, { state: 'ready' })) }, 202)
    }
  }
  if (what === 'env-copies') {
    const c = copies.find((x) => x.id === key)
    if (!c) return sorry('not found', 404)
    if (method === 'GET') return json(c)
    if (method === 'DELETE' && !sub) {
      c.state = 'deleting'
      return json(job('environment', `Delete ${c.name}`, 2000, () => void (copies = copies.filter((x) => x !== c))), 202)
    }
    if (sub === 'cancel') return sorry('the copy is not being made')
    if (sub === 'extend') {
      const max = envs.find((e) => e.id === c.environment)?.limits.maxHours || 168
      const to = new Date(c.expires ?? Date.now()).getTime() + body.hours * 3600e3
      if (to > new Date(c.created).getTime() + max * 3600e3) return sorry(`copies of this environment live at most ${max} hours`)
      c.expires = new Date(to).toISOString()
    } else if (sub === 'forwards' && method === 'POST') {
      const m = c.machines.find((x) => x.source === body.machine)
      c.forwards = [...c.forwards, { ...body, hostPort: body.hostPort || 21000 + ++seq, address: m?.nics[0]?.address ?? '' }]
    } else if (sub === 'forwards') c.forwards = c.forwards.filter((f) => f.hostPort !== Number(extra))
    return json(c)
  }
  if (method === 'POST' && !key) {
    const m = w.byUUID(body.machine)
    if (!m) return sorry('choose a machine', 422)
    const t: Trial = { ...body, id: id(), machineName: m.name, owner: 'demo', created: at(0), state: 'running' }
    trials = [t, ...trials]
    return json({ trial: t, job: job('trial', `Try a change on a copy of ${m.name}`, 6000, () => void Object.assign(t, { state: 'passed', tried: outcome() })) }, 202)
  }
  const t = trials.find((x) => x.id === key)
  if (!t) return sorry('not found', 404)
  if (method === 'GET') return json(t)
  if (method === 'DELETE') {
    trials = trials.filter((x) => x !== t)
    return json(undefined, 204)
  }
  if (sub === 'apply') {
    if (t.state !== 'passed') return sorry('only a change that passed on the copy is made on the real machine')
    t.state = 'applying'
    return json({ trial: t, job: job('trial', `Make the tried change on ${t.machineName}`, 5000, () => void Object.assign(t, { state: 'applied', real: { ...outcome('demo'), snapshot: `before-trial-${t.id}` } })) }, 202)
  }
  if (!t.real) return sorry('there is nothing to go back to')
  t.state = 'reverted'
  return json(t)
}
