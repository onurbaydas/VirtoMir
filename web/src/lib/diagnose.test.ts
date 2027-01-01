import { beforeEach, describe, expect, it, vi } from 'vitest'

const calls = vi.hoisted(() => [] as unknown[][])
vi.mock('./router.svelte', () => ({ router: {} }))
vi.mock('./api', () => ({
  api: {
    settings: async () => ({ cpuLimit: 50, vcpus: 2, bootDevices: ['x'], hotplugMemoryMiB: 1 }),
    saveSettings: async (...a: unknown[]) => (calls.push(a), { appliesOnNextBoot: true }),
    put: async (...a: unknown[]) => void calls.push(['PUT', ...a]),
    post: async (...a: unknown[]) => void calls.push(['POST', ...a]),
  },
}))
import { applyAction, changeText, say, sure, texts, type Answer, type Capacity, type Msg, type WhatIf } from './diagnose'
import { diagnoseDemo } from './demo/diagnose'
import * as w from './demo/world'

beforeEach(() => void (calls.length = 0))

describe('remedies', () => {
  const label = { t: 'x' }
  it('change only their fields of the settings', async () => {
    expect(await applyAction({ kind: 'settings', label, set: { cpuLimit: 0 } }, 'u')).toBe(true)
    expect(calls).toEqual([['u', { cpuLimit: 0, vcpus: 2 }]])
  })
  it('use the call they name, and a link is none', async () => {
    await applyAction({ kind: 'call', label, method: 'PUT', path: '/a', body: { n: 1 } }, 'u')
    await applyAction({ kind: 'call', label, method: 'POST', path: '/b' }, 'u')
    expect(calls).toEqual([['PUT', '/a', { n: 1 }], ['POST', '/b', undefined]])
    await expect(applyAction({ kind: 'link', label, href: '/' }, 'u')).rejects.toThrow()
  })
  it('say sentences with their values', () => {
    expect(say({ t: 'Give it {n} vCPUs', v: { n: '4' } })).toBe('Give it 4 vCPUs')
    expect([sure(90), sure(60), sure(10)]).toEqual(['Very likely', 'Likely', 'Possible'])
  })
})

it('words a change like the activity page', () => {
  const text = changeText({ time: '2026-01-01T00:00:00Z', method: 'POST', path: '/api/v1/domains/u1/actions/start' }, new Map([['u1', 'web']]))
  expect(text).toContain('web')
  expect(text).not.toContain('undefined')
  expect(changeText({ time: '', outside: true }, new Map())).toBe('Changed outside this panel')
})

describe('demo', () => {
  const get = (path: string, q = {}) => {
    const r = diagnoseDemo(w.SELF, 'GET', path.split('/'), new URLSearchParams(q))
    return { status: r?.status, body: r && JSON.parse(r.body) }
  }
  it('accounts for every running machine of a host that dies', () => {
    for (const h of w.HOSTS) {
      const r = get('whatif', { kind: 'host', host: h.id }).body as WhatIf
      expect(r.stops.length + r.moves.length).toBe(w.onHost(h.id).filter((m) => m.state === 'running' && !m.template).length)
      expect(r.hosts.every((x) => x.freeMiB >= 0 && x.id !== h.id)).toBe(true)
    }
    expect((get('whatif/capacity').body as Capacity).hosts).toHaveLength(w.HOSTS.length)
  })
  it('knows what it does not have', () => {
    expect([get('whatif', { kind: 'pool', name: 'nope' }).status, get('domains/nope/diagnosis').status, get('elsewhere').status]).toEqual([404, 404, undefined])
  })
  it('uses only sentences the daemon has', () => {
    const known = new Set(texts())
    const seen: string[] = []
    const walk = (v: unknown) => {
      if (Array.isArray(v)) v.forEach(walk)
      else if (v && typeof v === 'object') {
        if (typeof (v as Msg).t === 'string') seen.push((v as Msg).t)
        Object.values(v).forEach(walk)
      }
    }
    for (const m of w.machines) walk(get(`domains/${m.uuid}/diagnosis`).body as Answer)
    for (const h of w.HOSTS) for (const planned of ['true', 'false']) walk(get('whatif', { kind: 'host', host: h.id, planned }).body)
    for (const p of w.pools) walk(get('whatif', { kind: 'pool', name: p.name }).body)
    for (const n of w.networks) walk(get('whatif', { kind: 'network', name: n.name }).body)
    for (const p of ['incidents', 'host/diagnosis', 'whatif/capacity']) walk(get(p).body)
    expect(seen.length).toBeGreaterThan(20)
    expect(seen.filter((x) => !known.has(x))).toEqual([])
  })
})
