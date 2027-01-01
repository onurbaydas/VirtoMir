// The demo's machines from backups, proofs and comparison of backups (docs/instant.md).
import type { InstantOverview, Measure, Proof, ProofPlan } from '../instant'

const D = 86400e3
const ago = (days: number) => new Date(Date.now() - days * D).toISOString()

interface DemoBackup {
  id: string
  domain: string
  domainUuid: string
  created: string
  sizeBytes: number
}
export interface InstantDemo {
  status: number
  json?: unknown
  /** A job to start; done runs at its end with the UUID of the machine that was made, if any. result: what the job answers with instead. */
  job?: { kind: string; title: string; machine?: string; result?: string; done: (uuid: string) => void }
  /** A machine that is deleted again. */
  remove?: string
}

let state: InstantOverview | null = null
let seq = 0

function start(backups: DemoBackup[]): InstantOverview {
  const names = [...new Map(backups.map((b) => [b.domainUuid, b])).values()]
  const past = (b: DemoBackup): Measure[] =>
    Array.from({ length: 8 }, (_, i) => ({ backup: `${b.id}-${i}`, created: ago(i + 1), changed: 0.015 + (i % 3) * 0.004, noise: 0.12, turned: 0.01, samples: 410, verdict: 'clean', usualChanged: 0.019, usualTurned: 0.01 }))
  const senses: InstantOverview['senses'] = names.map((b) => ({ uuid: b.domainUuid, name: b.domain, state: 'clean', learned: 8, needed: 5, lastClean: '', measures: past(b) }))
  const files = senses.find((s) => s.name.startsWith('win')) ?? senses.at(-1)
  if (files && senses.length > 1) {
    Object.assign(files, { state: 'suspicious', lastClean: files.measures[1].backup })
    Object.assign(files.measures[0], { changed: 0.61, noise: 0.96, turned: 0.91, verdict: 'suspicious' })
  }
  const plans: ProofPlan[] = names.length
    ? [{ id: 'plan-1', name: 'Shop', enabled: true, every: 'monthly', day: 1, weekday: 0, at: '04:00', bootMinutes: 10, checkMinutes: 5, lastRun: ago(12), nextRun: ago(-18),
        machines: names.slice(0, 2).map((b) => ({ uuid: b.domainUuid, name: b.domain, checks: [{ kind: 'port', port: b.domain.startsWith('db') ? 5432 : 443 }] })) }]
    : []
  return { settings: { senseOff: false, moveLimitMiB: 0 }, sessions: [], looks: [], plans, proofs: names.length ? [proof(plans[0].name, plans[0].machines, backups, 12)] : [], senses }
}

function proof(name: string, machines: ProofPlan['machines'], backups: DemoBackup[], days = 0): Proof {
  return {
    id: `proof-${++seq}`, name, by: 'demo', started: ago(days), finished: new Date(Date.now() - days * D + 96e3).toISOString(), result: 'passed',
    machines: machines.map((m) => {
      const b = backups.find((x) => x.domainUuid === m.uuid)
      return { uuid: m.uuid, name: m.name, backup: b?.id ?? '', backupTime: b?.created ?? ago(days), result: 'passed', reason: 'its system came up in 21 s' + (m.checks.length === 1 ? ' and its check passed' : m.checks.length ? ` and all ${m.checks.length} checks passed` : '; no services were named to check'),
        os: 'Debian GNU/Linux 13 (trixie)', readySec: 2.1, bootSec: 21, checks: m.checks.map((c) => ({ ...c, ok: true })), screen: false }
    }),
  }
}

const no = (error: string, status = 422): InstantDemo => ({ status, json: { error } })

/** Answers /instant…; undefined: not one of them. */
export function instantDemo(method: string, path: string, body: any, ctx: { backups: DemoBackup[]; machines: string[] }): InstantDemo | undefined {
  if (path !== '/instant' && !path.startsWith('/instant/')) return undefined
  const st = (state ??= start(ctx.backups))
  const [, , what, id, action] = path.split('/')
  if (!what) return { status: 200, json: st }
  if (what === 'settings') {
    st.settings = { senseOff: !!body?.senseOff, moveLimitMiB: Number(body?.moveLimitMiB) || 0 }
    return { status: 200, json: st.settings }
  }
  if (what === 'looks' && !id) {
    const b = ctx.backups.find((x) => x.id === body?.backup)
    if (!b) return no(`not found: no backup ${body?.backup}`, 404)
    if (!/db|shop|web|erp/i.test(b.domain)) return no('no MariaDB, MySQL, PostgreSQL or MongoDB server was found in this backup', 409)
    const look = st.looks.find((x) => x.machine.backup === b.id)?.id ?? `look-${++seq}`
    return { status: 202, job: { kind: 'instant-look', title: 'Find the databases in a backup', result: look, done: () => {
      if (st.looks.some((x) => x.id === look)) return
      st.looks.unshift({ id: look, state: 'running', network: 'off', by: 'demo', started: new Date().toISOString(), until: new Date(Date.now() + 3600e3).toISOString(),
        found: [{ engine: 'postgresql', version: '17.2', databases: [{ name: 'shop', sizeBytes: 812 * 2 ** 20, tables: 4 }, { name: 'crm', sizeBytes: 96 * 2 ** 20, tables: 2 }] }],
        machine: { uuid: '', name: `look-${b.domain}`, backup: b.id, domain: b.domain, origin: b.domainUuid, created: b.created, pool: 'default', needBytes: b.sizeBytes, notes: [] } })
    } } }
  }
  if (what === 'looks') {
    const [db, last] = path.split('/').slice(6)
    if (!st.looks.some((x) => x.id === id)) return no('not found: this backup is not open any more', 404)
    if (last === 'tables') return { status: 200, json: { tables: db === 'shop' ? ['public.customers', 'public.order_items', 'public.orders', 'public.products'] : ['public.contacts', 'public.notes'] } }
    return no('The demo has no data to hand out; this needs a real host.')
  }
  if (what === 'sessions' && st.looks.some((x) => x.id === id)) {
    st.looks = st.looks.filter((x) => x.id !== id)
    return { status: 204 }
  }
  if (what === 'sessions' && !id) {
    const b = ctx.backups.find((x) => x.id === body?.backup)
    if (!b) return no(`not found: no backup ${body?.backup}`, 404)
    if (ctx.machines.includes(body.name)) return no(`A machine named ${body.name} already exists.`, 409)
    return { status: 202, job: { kind: 'instant', title: `Start ${body.name} from a backup`, machine: body.name, done: (uuid) => {
      st.sessions.unshift({ id: `run-${++seq}`, state: 'running', network: body.network || 'off', by: 'demo', started: new Date().toISOString(), readySec: 2.4,
        machine: { uuid, name: body.name, backup: b.id, domain: b.domain, origin: b.domainUuid, created: b.created, pool: body.pool || 'default', needBytes: b.sizeBytes, notes: [] } })
    } } }
  }
  if (what === 'sessions') {
    const s = st.sessions.find((x) => x.id === id)
    if (!s) return no('not found: no machine from a backup with this ID', 404)
    if (action === 'move') {
      s.state = 'moving'
      return { status: 202, job: { kind: 'instant-move', title: 'Move a machine out of its backup', done: () => Object.assign(s, { state: 'moved', finished: new Date().toISOString(), untouched: true }) } }
    }
    st.sessions = st.sessions.filter((x) => x !== s)
    return { status: 204, remove: s.state === 'moved' ? undefined : s.machine.uuid }
  }
  const prove = (name: string, machines: ProofPlan['machines']): InstantDemo => ({ status: 202, job: { kind: 'proof', title: 'Prove backups', done: () => void st.proofs.unshift(proof(name, machines, ctx.backups)) } })
  if (what === 'prove') {
    const b = ctx.backups.find((x) => x.id === body?.backup)
    return b ? prove(b.domain, [{ uuid: b.domainUuid, name: b.domain, checks: [] }]) : no(`not found: no backup ${body?.backup}`, 404)
  }
  if (what === 'plans' && !id) {
    const p = { ...body, id: body.id || `plan-${++seq}`, nextRun: body.enabled ? ago(-18) : undefined } as ProofPlan
    st.plans = [...st.plans.filter((x) => x.id !== p.id), p]
    return { status: 200, json: p }
  }
  if (what === 'plans') {
    const p = st.plans.find((x) => x.id === id)
    if (!p) return no('not found: no such proof plan', 404)
    if (action === 'run') return p.recovery ? no('The demo has no recovery plan to prove; this needs a real host.') : prove(p.name, p.machines)
    st.plans = st.plans.filter((x) => x !== p)
    return { status: 204 }
  }
  if (what === 'senses') {
    const s = st.senses.find((x) => x.uuid === decodeURIComponent(id))
    const m = s?.measures.find((x) => x.backup === body?.backup)
    if (!s || !m) return no('not found: no suspicious backup with this ID', 404)
    m.fine = true
    Object.assign(s, { state: 'clean', lastClean: '' })
    return { status: 204 }
  }
  return no('The demo has no machine to take a picture of; this needs a real host.')
}
