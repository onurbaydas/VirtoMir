// The demo's cloud standby, kept in the page per host.
import type { CloudCopy, StandbyAccount, StandbyPlan, StandbyRule } from '../standby'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const ago = (h: number) => new Date(Date.now() - h * 3_600_000).toISOString()
const states = new Map<string, { plans: StandbyPlan[]; rules: StandbyRule[] }>()
const copy = (name: string, h: number): CloudCopy => ({ image: `ami-${name}-${h}`, text: `AMI ${name}`, taken: ago(h) })

function of(host: string, accounts: StandbyAccount[]) {
  let s = states.get(host)
  if (!s) {
    s = { plans: [], rules: [] }
    const aws = accounts.find((a) => a.copies)
    const other = accounts.find((a) => !a.copies)
    const m = w.machines.find((x) => x.host === host && x.state === 'running')
    if (host === w.SELF.id && aws && m) s.plans = [{ machine: m.uuid, name: m.name, account: aws.name, hours: 24, keep: 3, ports: '443', size: '', copies: [copy(m.name, 55), copy(m.name, 31), copy(m.name, 7)], tried: ago(7), next: ago(-17) }]
    if (host === w.SELF.id && other) s.rules = [{ id: 'd1', name: 'Shop', on: true, account: other.name, region: 'fsn1', size: 'cx22', image: '1', network: 'public', sshKey: '', metric: 'cpu', machines: [], above: 85, below: 50, minutes: 10, max: 3, service: '', port: 80, out: [], now: 0, known: true }]
    states.set(host, s)
  }
  return s
}

export function standbyDemo(host: string, method: string, parts: string[], body: any, accounts: StandbyAccount[], services: { id: string; name: string }[], cpu: number, job: (kind: string, title: string, ms: number, done?: () => string | void) => unknown) {
  const s = of(host, accounts)
  const show = () => json({ ...s, rules: s.rules.map((r) => ({ ...r, now: cpu })), accounts, services })
  if (!parts[1]) return show()
  const id = decodeURIComponent(parts[2] ?? '')
  if (parts[1] === 'rules') {
    if (method === 'DELETE') return json(job('standby', 'Delete a rule and its machines in the cloud', 2000, () => void (s.rules = s.rules.filter((r) => r.id !== id))), 202)
    if (body.below > body.above - 10) return json({ error: 'the lower limit has to be at least 10 below the upper one, or machines come and go' }, 422)
    const old = s.rules.find((r) => r.id === body.id)
    const r: StandbyRule = { ...body, id: old?.id ?? `r${Date.now()}`, out: old?.out ?? [], now: cpu, known: true }
    s.rules = [...s.rules.filter((x) => x !== old), r]
    return json(r)
  }
  const m = w.machines.find((x) => x.uuid === id)
  const p = s.plans.find((x) => x.machine === id)
  if (method === 'PUT') {
    if (!m) return json({ error: 'no such machine' }, 404)
    if (!accounts.find((a) => a.name === body.account)?.copies) return json({ error: 'choose a cloud account' }, 422)
    if (p && p.account !== body.account && p.copies.length) return json({ error: `there are copies in ${p.account}: delete the plan with its copies first` }, 409)
    if (p) Object.assign(p, body)
    else s.plans.push({ machine: id, name: m.name, copies: [], ...body })
    return show()
  }
  if (!p) return json({ error: 'there is no plan for this machine' }, 404)
  const busy = (what: StandbyPlan['busy'], title: string, ms: number, done: () => void) => {
    p.busy = what
    return json(job('standby', title, ms, () => { p.busy = ''; done() }), 202)
  }
  if (method === 'DELETE') return p.started ? json({ error: `${p.name} runs in the cloud now; delete that machine first` }, 409) : busy('delete', `Delete the copies in the cloud of ${p.name}`, 2000, () => void (s.plans = s.plans.filter((x) => x !== p)))
  if (parts[3] === 'copy') {
    if (p.started) return json({ error: `${p.name} runs in the cloud now; no copies are made until that machine is deleted` }, 409)
    return busy('copy', `Copy to the cloud: ${p.name}`, 5000, () => Object.assign(p, { copies: [...p.copies, { ...copy(p.name, 0), image: `ami-${Date.now()}` }].slice(-p.keep), tried: ago(0), next: ago(-p.hours) }))
  }
  if (parts[3] === 'end') return busy('delete', `Delete in the cloud: ${p.name}`, 2500, () => void (p.started = undefined))
  if (!p.copies.length) return json({ error: `there is no copy of ${p.name} in the cloud yet` }, 409)
  return busy('start', `Start in the cloud: ${p.name}`, 5000, () => void (p.started = { id: 'eu-central-1~i-0abc', name: `${p.name}-standby-3fa91c`, address: '203.0.113.80', made: ago(0), monthly: 30.4, currency: 'USD' }))
}
