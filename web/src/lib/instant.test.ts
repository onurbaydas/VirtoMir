import { describe, expect, it, vi } from 'vitest'
vi.mock('./router.svelte', () => ({ router: {} }))
import { checkLabel, instantName, newPlan, planProblem, senseReason } from './instant'
import { instantDemo } from './demo/instant'

describe('instant', () => {
  it('makes names a machine may have', () => {
    expect(instantName('web-01')).toBe('web-01-now')
    expect(instantName('Windows Server (2)')).toMatch(/^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/)
    expect(instantName('ğ'.repeat(90))).toMatch(/^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/)
  })

  it('says what is missing in a plan', () => {
    const p = newPlan()
    expect(planProblem(p)).not.toBe('')
    p.machines = [{ uuid: 'a', name: 'db', checks: [{ kind: 'port', port: 5432 }, { kind: 'service', name: 'postgresql@17-main' }, { kind: 'http', port: 80 }] }]
    expect(planProblem(p)).toBe('')
    p.machines[0].checks.push({ kind: 'service', name: "x'; rm" })
    expect(planProblem(p)).toContain('db')
    p.machines[0].checks = [{ kind: 'port', port: 0 }]
    expect(planProblem(p)).toContain('65535')
    expect(planProblem({ ...newPlan(), recovery: 'r1' })).toBe('')
  })

  it('explains a suspicion with the numbers', () => {
    const s = senseReason({ backup: 'b', created: '', changed: 0.62, noise: 0.95, turned: 0.9, samples: 400, verdict: 'suspicious', usualChanged: 0.021, usualTurned: 0 })
    for (const n of ['62%', '2.1%', '95%', '90%']) expect(s).toContain(n)
    expect(checkLabel({ kind: 'http', port: 443, tls: true })).toBe('https :443/')
  })

  it('the demo starts, moves, discards and proves like a host', () => {
    const ctx = { backups: [{ id: 'web/1', domain: 'web', domainUuid: 'w', created: new Date().toISOString(), sizeBytes: 1e9 }], machines: ['web'] }
    const ask = (method: string, path: string, body?: unknown, at = '', search = '') => instantDemo(method, '/instant' + path, body, { ...ctx, query: new URLSearchParams({ path: at, search }) })
    expect(ask('POST', '/sessions', { backup: 'nope', name: 'x' })?.status).toBe(404)
    expect(ask('POST', '/sessions', { backup: 'web/1', name: 'web' })?.status).toBe(409)
    const r = ask('POST', '/sessions', { backup: 'web/1', name: 'web-now' })
    expect(r?.status).toBe(202)
    r!.job!.done!('uuid-1')
    const over = () => ask('GET', '')!.json as { sessions: { id: string; state: string }[]; proofs: unknown[] }
    const id = over().sessions[0].id
    ask('POST', `/sessions/${id}/move`)!.job!.done!('')
    expect(over().sessions[0].state).toBe('moved')
    expect(ask('DELETE', `/sessions/${id}`)?.status).toBe(204)
    const db = ask('POST', '/looks', { backup: 'web/1' })!.job!
    db.done('')
    expect((ask('GET', `/looks/${db.result}/databases/postgresql/shop/tables`)!.json as { tables: string[] }).tables).toContain('public.orders')
    expect(ask('GET', `/looks/${db.result}/databases/postgresql/shop/dump`)?.status).toBe(422)
    const files = ask('GET', `/looks/${db.result}/folder`, undefined, '/home')!.json as { files: { path: string; folder: boolean }[] }
    expect(files.files).toMatchObject([{ path: '/home/ayse', folder: true }])
    const mail = ask('GET', `/looks/${db.result}/messages`, undefined, '/var/vmail/example.com/ayse', 'contract deniz')!.json as { messages: unknown[]; searched: number }
    expect([mail.messages.length, mail.searched]).toEqual([2, 6])
    expect(ask('GET', `/looks/${db.result}/message`, undefined, '/var/mail/root')?.status).toBe(422)
    expect(ask('DELETE', `/sessions/${db.result}`)?.status).toBe(204)
    expect(ask('GET', `/looks/${db.result}/databases/postgresql/shop/tables`)?.status).toBe(404)
    const before = over().proofs.length
    ask('POST', '/prove', { backup: 'web/1' })!.job!.done!('')
    expect(over().proofs.length).toBe(before + 1)
    expect(ask('GET', '/proofs/x/report')?.status).toBe(422)
    expect(instantDemo('GET', '/backups', null, ctx)).toBeUndefined()
  })
})
