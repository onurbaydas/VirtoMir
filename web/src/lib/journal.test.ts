import { describe, expect, it, vi } from 'vitest'
import { bars, copyPool, copyText, defaults, momentFor, range, segments, type Span } from './journal'

vi.mock('./api', () => ({ api: {} }))

const T = Date.parse('2026-12-01T10:00:00Z')
const at = (s: number) => new Date(T + s * 1000).toISOString()
const now = T + 1000_000
const spans: Span[] = [{ from: at(0), to: at(100) }, { from: at(300), to: at(300), point: true }, { from: at(500), to: at(600), open: true }]

describe('going back in time', () => {
  it('covers everything up to now while it goes on', () => {
    expect(range(spans, now)).toEqual({ from: T, to: now })
    expect(range(spans.slice(0, 1), now)).toEqual({ from: T, to: T + 100_000 })
    expect(range([], now)).toBeNull()
  })
  it('gives the last state before a time in a gap', () => {
    const m = (s: number) => (momentFor(spans, T + s * 1000, now)! - T) / 1000
    expect([m(-5), m(50), m(200), m(300), m(450), m(700), m(5000)]).toEqual([0, 50, 100, 300, 300, 700, 1000])
    expect(momentFor([], T, now)).toBeNull()
  })
  it('draws gaps', () => {
    const s = segments(spans, now)
    expect(s.map((x) => x.left)).toEqual([0, 30, 50])
    expect(s[0].width).toBe(10)
    expect(s[1].width).toBeGreaterThan(0)
  })
  it('spreads what was written over the bars', () => {
    const b = bars({ spans, activity: [{ from: at(0), to: at(200), bytes: 200 }, { from: at(900), to: at(900), bytes: 400 }] }, 10, now)
    expect(b.map((x) => Math.round(x * 100) / 100)).toEqual([0.25, 0.25, 0, 0, 0, 0, 0, 0, 0, 1])
  })
  it('prefers another pool than the disks usually are in', () => {
    const v = { protected: false, interval: true, running: true, diskBytes: 50 * 2 ** 30, pools: ['default', 'vault'] }
    expect(defaults(v)).toMatchObject({ pool: 'vault', maxGiB: 100, mode: 'continuous' })
    expect(defaults({ ...v, pools: [], diskBytes: 0 })).toMatchObject({ pool: '', maxGiB: 20 })
  })
})

describe('a copy on another host', () => {
  it('says how far it is', () => {
    expect(copyText({ state: 'live', done: 1, until: at(0) }, 'kvm-2', T + 2400)).toContain('2 s')
    expect(copyText({ state: 'live', done: 1 }, 'kvm-2', T)).toContain('0 s')
    expect(copyText({ state: 'broken', done: 0, error: 'no route' }, 'kvm-2')).toContain('no route')
  })
  it('suggests a pool', () => {
    expect([copyPool(['default', 'big']), copyPool(['default']), copyPool([])]).toEqual(['big', 'default', ''])
  })
})
