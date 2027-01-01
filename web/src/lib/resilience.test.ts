import { describe, expect, it, vi } from 'vitest'
import { chartPoints, missing, newCheck, newWatch } from './resilience'
import { resilienceDemo } from './demo/resilience'

vi.mock('./router.svelte', () => ({ router: {} }))

describe('resilience', () => {
  it('says what is missing', () => {
    const w = newWatch()
    expect(missing(w)).toBe('')
    expect(missing({ ...w, checks: [] })).toBe('check')
    expect(missing({ ...w, checks: [newCheck('service')] })).toBe('service')
    expect(missing({ ...w, checks: [{ kind: 'tcp', port: 70000 }] })).toBe('port')
    expect(missing({ ...w, service: 'a; b' })).toBe('service')
    expect(missing({ ...w, checks: [newCheck('http'), newCheck('heartbeat')] })).toBe('')
  })

  it('draws a history, also a flat one', () => {
    const p = (t: number, v: number) => ({ t: new Date(t).toISOString(), v })
    expect(chartPoints([p(0, 1)], 100, 20)).toBe('')
    expect(chartPoints([p(0, 1), p(1000, 3)], 100, 20)).toBe('0.0,20.0 100.0,0.0')
    expect(chartPoints([p(0, 5), p(1000, 5)], 100, 20)).toBe('0.0,10.0 100.0,10.0')
  })

  it('has a demo that answers like a host', () => {
    const start = vi.fn((kind: string, title: string) => ({ id: 'j1', kind, title, state: 'running' }))
    const call = (method: string, parts: string[], body?: unknown, key = '') => {
      const r = resilienceDemo(method, parts, new URLSearchParams(key ? { key } : {}), body, 'a1b2c3d4e5f60718', start as never)!
      return { status: r.status, json: r.body ? JSON.parse(r.body) : undefined }
    }
    const power = () => call('GET', ['resilience', 'power']).json
    const busy = power().hosts.find((x: { blockers: string[] }) => x.blockers.length)
    expect(call('POST', ['resilience', 'power', busy.id, 'sleep']).status).toBe(409)
    expect(call('POST', ['resilience', 'power', busy.id, 'wake']).status).toBe(409)
    expect(busy.canEmpty).toBe(true)
    expect(call('PUT', ['resilience', 'power'], { auto: true, gather: true, idleMinutes: 60 }).json.gather).toBe(true)
    expect(call('PUT', ['resilience', 'power'], { auto: true, idleMinutes: 5 }).status).toBe(422)
    expect(call('PUT', ['resilience', 'power'], { auto: true, idleMinutes: 120, maySleep: [busy.id] }).json.hosts.filter((x: { maySleep: boolean }) => x.maySleep)).toHaveLength(1)
    const h = call('GET', ['resilience', 'health']).json
    expect(h.findings.length).toBeGreaterThan(0)
    expect(call('GET', ['resilience', 'health', 'history'], undefined, h.findings[0].key).json.points.length).toBeGreaterThan(10)
    expect(call('GET', ['resilience', 'health', 'history'], undefined, 'x').status).toBe(404)
    expect(call('PUT', ['resilience', 'health', 'settings'], { autoEvacuate: true }).json.settings.autoEvacuate).toBe(true)
    expect(call('GET', ['resilience', 'evacuation']).json.problems).toEqual([])
    expect(call('POST', ['resilience', 'evacuation']).status).toBe(202)
    const path = ['domains', 'm1', 'app-checks']
    expect(call('GET', path).json.watch).toBeNull()
    expect(call('PUT', path, { ...newWatch(), checks: [] }).status).toBe(422)
    expect(call('PUT', path, newWatch()).json.state.health).toBe('ok')
    expect(call('DELETE', path).status).toBe(204)
    expect(call('GET', path).json.watch).toBeNull()
  })
})
