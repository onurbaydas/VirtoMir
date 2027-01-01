// The demo's workflows: they can be made, changed and run. A run goes through its steps in a few
// seconds and touches nothing else of the demo.
import type { Result, Run, Step, Workflow, WorkflowView } from '../workflows'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: v === undefined ? '' : JSON.stringify(v), type: 'application/json' })
const sorry = (error: string, status = 409) => json({ error }, status)
const at = (min: number) => new Date(Date.now() + min * 60e3).toISOString()
let seq = 0
const id = () => (0xa0000000 + ++seq).toString(16)

const web = w.machines.find((m) => m.name === 'ci-runner-03')!.uuid
const steps: Step[] = [
  { kind: 'snapshot', machines: [web], keep: 3, seconds: 600 },
  { kind: 'command', machines: [web], script: 'apt-get update && apt-get -y upgrade', seconds: 3600 },
  { kind: 'ask', text: 'Updated. Restart it now?', seconds: 86400 },
  { kind: 'power', machines: [web], action: 'reboot', seconds: 180 },
  { kind: 'until', machines: [web], check: 'agent', seconds: 300 },
]
const onFailure: Step[] = [{ kind: 'tell', text: '{workflow}: {error}' }]
const done = (s: Step, output = ''): Result => ({ step: s, state: 'done', started: at(-60 * 24), finished: at(-60 * 24 + 1), output })
const all: WorkflowView[] = [
  {
    id: 'wf0001', name: 'Update the CI runner', enabled: true, when: { kind: 'time', every: 'weekly', weekday: 0, at: '04:00' }, next: at(60 * 40), steps, onFailure, hasSecret: false,
    runs: [{ id: 'run001', workflow: 'wf0001', by: 'demo', started: at(-60 * 24), finished: at(-60 * 24 + 6), state: 'done', steps: [done(steps[0], 'ci-runner-03: wf-wf0001-20270101-040000'), done(steps[1], 'ci-runner-03: 3 upgraded, 0 newly installed, 0 to remove'), done(steps[2], 'demo let it go on'), done(steps[3]), done(steps[4]), { step: onFailure[0], onFailure: true, state: 'skipped' }] }],
  },
  {
    id: 'wf0002', name: 'Start again when it is down', enabled: true, when: { kind: 'alert', alerts: ['vm.down', 'vm.crashed'], machines: [] }, hasSecret: false, onFailure: [], runs: [],
    steps: [{ kind: 'power', machines: ['trigger'], action: 'start', seconds: 180 }, { kind: 'until', machines: ['trigger'], check: 'agent', seconds: 300 }, { kind: 'tell', text: '{workflow}: {alert}' }],
  },
]

function go(r: Run) {
  if (r.finished) return
  const now = new Date().toISOString()
  const cur = r.steps.find((s) => s.state === 'running')
  if (cur) Object.assign(cur, { state: 'done', finished: now })
  const next = r.steps.find((s) => !s.state && !s.onFailure)
  if (!next) {
    for (const s of r.steps) s.state ??= 'skipped'
    Object.assign(r, { state: 'done', finished: now })
    return
  }
  const ask = next.step.kind === 'ask'
  Object.assign(next, { state: ask ? 'waiting' : 'running', started: now })
  r.state = ask ? 'waiting' : 'running'
  if (!ask) setTimeout(() => go(r), 1500)
}
function end(r: Run, state: 'stopped' | 'failed') {
  const now = new Date().toISOString()
  for (const s of r.steps) s.state = !s.state ? 'skipped' : s.state === 'running' || s.state === 'waiting' ? state : s.state
  Object.assign(r, { state, finished: now })
}

// eslint-disable-next-line @typescript-eslint/no-explicit-any
export function workflowsDemo(method: string, parts: string[], body: any) {
  const [what, key, sub] = parts
  if (what === 'workflow-runs') {
    const r = all.flatMap((x) => x.runs).find((x) => x.id === key)
    if (!r || r.finished) return sorry('it is not running any more')
    if (sub === 'stop') end(r, 'stopped')
    else if (r.state !== 'waiting') return sorry('it does not wait for an answer')
    else if (!body?.goOn) end(r, 'failed')
    else {
      Object.assign(r.steps.find((s) => s.state === 'waiting')!, { state: 'done', finished: new Date().toISOString(), output: 'demo let it go on' })
      go(r)
    }
    return json(undefined, 204)
  }
  if (what !== 'workflows') return sorry('Not available in the demo: this needs a real host.', 422)
  if (!key && method === 'GET') return json({ workflows: all })
  const i = all.findIndex((x) => x.id === key)
  if (key && i < 0) return sorry('no such workflow', 404)
  if (method === 'DELETE') {
    if (all[i].runs.some((r) => !r.finished)) return sorry('it is running; stop it first')
    all.splice(i, 1)
    return json(undefined, 204)
  }
  if (sub === 'secret') {
    all[i].hasSecret = true
    return json({ secret: 'demo-secret-shown-once', path: `/api/v1/workflow-hooks/${key}` })
  }
  if (sub === 'run') {
    const x = all[i]
    if (x.runs.some((r) => !r.finished)) return sorry('it is running already')
    if ([...x.steps, ...x.onFailure].some((s) => s.machines?.includes('trigger'))) return sorry('it works on the machine an alert is about, so only an alert can start it')
    const r: Run = { id: id(), workflow: x.id, by: 'demo', started: new Date().toISOString(), state: 'running', steps: [...x.steps.map((s) => ({ step: s })), ...x.onFailure.map((s) => ({ step: s, onFailure: true }))] }
    x.runs.unshift(r)
    go(r)
    return json(r, 202)
  }
  const saved: Workflow = { id: key ?? id(), name: body.name, enabled: !!body.enabled, when: body.when, steps: body.steps ?? [], onFailure: body.onFailure ?? [] }
  if (key) Object.assign(all[i], saved)
  else all.push({ ...saved, hasSecret: false, runs: [] })
  return json(saved)
}
