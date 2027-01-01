import { describe, expect, it, vi } from 'vitest'
vi.mock('./router.svelte', () => ({ router: {} }))
import { workflowsDemo } from './demo/workflows'
import { newStep, stepText, TEMPLATES, workflowProblem, type Workflow, type WorkflowView } from './workflows'

const flow = (o: Partial<Workflow> = {}): Workflow => ({ id: '', name: 'a', enabled: true, when: { kind: 'manual' }, steps: [{ kind: 'tell', text: 'x' }], onFailure: [], ...o })
const read = () => JSON.parse(workflowsDemo('GET', ['workflows'], null).body).workflows as WorkflowView[]

describe('workflows', () => {
  it('says what is missing', () => {
    expect(workflowProblem(flow())).toBe('')
    for (const w of [flow({ name: ' ' }), flow({ steps: [] }), flow({ when: { kind: 'alert', alerts: [] } }), flow({ steps: [newStep('backup')] }), flow({ onFailure: [newStep('call')] }), flow({ steps: [{ ...newStep('until'), machines: ['m'], check: 'port' }] })]) expect(workflowProblem(w)).not.toBe('')
  })
  it('hides the path of an address, which may hold a key', () => {
    expect(stepText({ kind: 'call', url: 'https://hooks.example.com/T0/secret?x=1' }, String)).not.toContain('secret')
  })
  it('has templates that lack nothing but machines', () => {
    for (const x of TEMPLATES.slice(1)) {
      const w = x.make()
      for (const s of [...w.steps, ...w.onFailure]) if (s.machines && !s.machines.length) s.machines = ['m']
      expect(workflowProblem(w)).toBe('')
    }
  })
  it('runs in the demo, asks and goes on', () => {
    vi.useFakeTimers()
    const run = JSON.parse(workflowsDemo('POST', ['workflows', 'wf0001', 'run'], null).body)
    expect(workflowsDemo('POST', ['workflows', 'wf0001', 'run'], null).status).toBe(409)
    vi.advanceTimersByTime(10_000)
    expect(read()[0].runs[0].state).toBe('waiting')
    expect(workflowsDemo('POST', ['workflow-runs', run.id, 'answer'], { goOn: true }).status).toBe(204)
    vi.advanceTimersByTime(10_000)
    expect(read()[0].runs[0].state).toBe('done')
    expect(workflowsDemo('POST', ['workflows', 'wf0002', 'run'], null).status).toBe(409)
    vi.useRealTimers()
  })
})
