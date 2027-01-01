// The demo's repository: its plan can be applied and is then done; the demo's machines stay as
// they are. Other repositories need a real host.
import type { Job } from '../api'
import type { Plan, Source, SourceView, Step } from '../gitops'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: v === undefined ? '' : JSON.stringify(v), type: 'application/json' })
const sorry = (error: string, status = 422) => json({ error }, status)
const at = (min: number) => new Date(Date.now() + min * 60e3).toISOString()

const commit = '9f2c41d07be8a35516c0de44a1f7b8c29d3e6a10'
const has = (name: string) => w.machines.find((m) => m.name === name)
const step = (o: Partial<Step> & Pick<Step, 'kind' | 'name' | 'action'>): Step => ({ host: 'demo', changes: [], notes: [], file: 'hosts/demo.yaml', line: 1, ...o })
let steps: Step[] = [
  step({ kind: 'Network', name: 'shop', action: 'create', line: 3, changes: [{ field: 'mode', from: '', to: 'nat' }, { field: 'subnet', from: '', to: '10.40.0.0/24' }] }),
  step({
    kind: 'Machine', name: 'shop-web-1', action: 'create', line: 8,
    changes: [{ field: 'vcpus', from: '', to: '2' }, { field: 'memoryMiB', from: '', to: '4096' }, { field: 'diskGiB', from: '', to: '40' }, { field: 'image', from: '', to: 'debian-13' }, { field: 'network', from: '', to: 'shop' }, { field: 'firewall', from: '', to: 'in: drop, out: accept, 2 rules' }, { field: 'running', from: '', to: 'yes' }],
  }),
  ...['ci-runner-03'].filter(has).map((n) => step({ kind: 'Machine', name: n, uuid: has(n)!.uuid, action: 'change', line: 31, changes: [{ field: 'memoryMiB', from: '4096', to: '8192' }], notes: ['What a running machine cannot take counts from its next start'] })),
  ...['db-01'].filter(has).map((n) =>
    step({ kind: 'Machine', name: n, uuid: has(n)!.uuid, action: 'adopt', line: 40, changes: [{ field: 'backup', from: '', to: 'daily at 03:00, keeps 14' }], notes: ['There is a machine of this name that the repository did not make. It is left alone until you agree to take it over'] }),
  ),
]
const source: Source = { id: 'd00000000001', name: 'machines', url: 'https://github.com/example/machines.git', branch: 'main', folder: 'hosts', user: '', mode: 'show', paused: false, provider: 'github' }
let gone = false
let round = 0
const runs: SourceView['runs'] = [{ at: at(-60 * 26), by: 'demo', commit: '51d0c7a2f4', ok: true, lines: [{ text: 'ci-runner-03: setting autostart', bad: false }] }]
const plan = (): Plan => ({ id: `demo-${round}`, commit, steps, problems: [] })
const view = (): SourceView => ({ ...source, hasToken: true, hasSecret: true, owned: steps.filter((s) => s.kind === 'Machine' && s.action !== 'create' && s.action !== 'adopt').length, checked: at(-1), commit, subject: 'Add the shop', error: '', busy: false, plan: plan(), runs })

const exported = `kind: Machine
name: ci-runner-03
vcpus: 4
memoryMiB: 4096
diskGiB: 40
autostart: true
backup:
  every: daily
  at: "02:00"
  keep: 7
`
type Start = (kind: string, title: string, ms: number, done?: () => string | void) => Job
const real = 'Not available in the demo: this needs a real host.'

// eslint-disable-next-line @typescript-eslint/no-explicit-any
export function gitopsDemo(method: string, parts: string[], body: any, job: Start) {
  const [what, id, sub] = parts
  if (what === 'export') return { status: 200, body: exported, type: 'application/yaml' }
  if (what !== 'sources') return sorry(real)
  if (!id) return method === 'GET' ? json({ sources: gone ? [] : [view()], git: true }) : sorry(real)
  if (gone || id !== source.id) return sorry('no such repository', 404)
  if (method === 'DELETE') {
    gone = true
    return json(undefined, 204)
  }
  if (method === 'PUT') {
    if (body?.url !== source.url) return sorry(real)
    Object.assign(source, { name: body.name || source.name, branch: body.branch, folder: body.folder, mode: body.mode, paused: !!body.paused, provider: body.provider })
    return json(view())
  }
  if (sub === 'check') return json(view())
  if (sub === 'secret') return json({ secret: 'demo-secret-shown-once', path: `/api/v1/gitops-hooks/${id}` })
  if (sub === 'apply') {
    if (body?.plan !== plan().id) return sorry('the files or the machines have changed since you looked; look again', 409)
    const named = (body?.confirm ?? []) as string[]
    return json(
      job('gitops', `Apply ${source.name}`, 2500, () => {
        const done = steps.filter((s) => s.action === 'create' || s.action === 'change' || named.includes(`${s.kind} ${s.name}`))
        runs.unshift({ at: at(0), by: 'demo', commit, ok: true, lines: done.map((s) => ({ text: s.action === 'create' ? `${s.name} is made` : `${s.name}: changed`, bad: false })) })
        steps = steps.map((s) => (done.includes(s) ? { ...s, action: 'same', changes: [], notes: [] } : s))
        round++
      }),
      202,
    )
  }
  return sorry(real)
}
