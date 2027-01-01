import { beforeEach, describe, expect, it, vi } from 'vitest'
vi.mock('./router.svelte', () => ({ router: {} }))
import { endProblem, localInput, minutesLeft, needsAttention, sorted, type Approval } from './approvals'
import { accessDemo, approvalsDemo, resetApprovalsDemo } from './demo/approvals'

const read = (r: { body: string }) => JSON.parse(r.body)

describe('approvals', () => {
  it('puts what needs somebody first', () => {
    const a = (id: string, state: string, created: string, more = {}) => ({ id, state, created, ...more }) as Approval
    const l = [a('new', 'done', '2026-03'), a('glass', 'done', '2026-01', { glass: true }), a('wait', 'waiting', '2026-02'), a('noted', 'done', '2026-04', { glass: true, seen: 'bo' })]
    expect(sorted(l).map((x) => x.id)).toEqual(['wait', 'glass', 'noted', 'new'])
    expect(needsAttention(l[3])).toBe(false)
  })
  it('knows how long is left and which ends are allowed', () => {
    const now = Date.parse('2026-05-01T10:00:00Z')
    expect([minutesLeft('2026-05-01T10:00:30Z', now), minutesLeft('2026-05-01T09:00:00Z', now)]).toEqual([1, 0])
    expect(endProblem('', now)).not.toBe('')
    expect(endProblem('2026-05-01T09:00:00Z', now)).not.toBe('')
    expect(endProblem('2026-07-01T09:00:00Z', now)).not.toBe('')
    expect(endProblem(localInput(new Date(now + 3600e3)), now)).toBe('')
  })
})

describe('demo', () => {
  beforeEach(resetApprovalsDemo)
  it('refuses the own request and approves another once', () => {
    const l = read(approvalsDemo('GET', [], null)).approvals as Approval[]
    const mine = l.find((a) => a.mine)!
    const other = l.find((a) => !a.mine && a.state === 'waiting')!
    expect(approvalsDemo('POST', [mine.id, 'approve'], { fingerprint: mine.fingerprint }).status).toBe(409)
    expect(approvalsDemo('POST', [other.id, 'approve'], { fingerprint: 'x' }).status).toBe(409)
    expect(read(approvalsDemo('POST', [other.id, 'approve'], { fingerprint: other.fingerprint })).state).toBe('done')
    expect(approvalsDemo('POST', [other.id, 'approve'], { fingerprint: other.fingerprint }).status).toBe(409)
    expect(approvalsDemo('POST', [mine.id, 'break-glass'], { reason: 'now' }).status).toBe(422)
  })
  it('gives what was asked for, for a while', () => {
    const k = read(accessDemo('GET', ['timed'], null)).asks[0]
    expect(accessDemo('POST', ['asks', k.id, 'give'], {}).status).toBe(200)
    const after = read(accessDemo('GET', ['timed'], null))
    expect([after.asks.length, after.timed.length]).toEqual([0, 2])
  })
})
