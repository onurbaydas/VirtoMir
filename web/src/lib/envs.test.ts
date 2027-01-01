import { describe, expect, it, vi } from 'vitest'
vi.mock('./router.svelte', () => ({ router: {} }))
import { checksText, envProblem, parseChecks, wayIn, type Environment } from './envs'
import { envsDemo } from './demo/envs'

const env = (o: Partial<Environment> = {}): Environment => ({ id: '', name: 'Shop', members: [{ machine: 'm', name: 'web', group: 0 }], limits: { maxCopies: 0, perUser: 0, maxHours: 0 }, operators: false, ...o })

describe('environments', () => {
  it('reads checks the way they are written', () => {
    const cs = parseChecks('80, http 443, service nginx, agent')!
    expect(cs).toEqual([{ kind: 'port', port: 80 }, { kind: 'http', port: 443 }, { kind: 'service', service: 'nginx' }, { kind: 'agent' }])
    expect(parseChecks(checksText(cs))).toEqual(cs)
    for (const bad of ['99999', 'service', 'foo 80', 'service a;b', 'http']) expect(parseChecks(bad)).toBeNull()
  })
  it('says what is missing', () => {
    expect(envProblem(env())).toBe('')
    expect(envProblem(env({ name: ' ' }))).toBe('name')
    expect(envProblem(env({ members: [] }))).toBe('machines')
    expect(envProblem(env({ members: [], project: 'p' }))).toBe('')
    const hook = { enabled: true, provider: 'github' as const, repo: 'me/shop', branches: '', hours: 200, linked: true, internet: false }
    expect(envProblem(env({ hook }))).toBe('hours')
    expect(envProblem(env({ hook: { ...hook, repo: 'shop' } }))).toBe('repo')
    expect(envProblem(env({ hook: { ...hook, hours: 5, script: 'x' } }))).toBe('machine')
  })
  it('names a way in', () => {
    expect(wayIn({ machine: 'm', port: 80, hostPort: 21000, address: '10.0.0.1' }, 'host')).toBe('host:21000')
  })
  it('the demo copies, extends and deletes', () => {
    const read = () => JSON.parse(envsDemo('GET', ['envs'], null).body)
    const first = read().environments[0]
    const made = JSON.parse(envsDemo('POST', ['envs', first.id, 'copies'], { name: '', hours: 2, linked: true, internet: false, forwards: [] }).body)
    expect(made.job.id).toBeTruthy()
    expect(read().copies.some((c: { id: string }) => c.id === made.copy.id)).toBe(true)
    expect(envsDemo('POST', ['env-copies', made.copy.id, 'extend'], { hours: 9999 }).status).toBe(409)
    expect(envsDemo('DELETE', ['env-copies', made.copy.id], null).status).toBe(202)
    expect(envsDemo('POST', ['env-hooks', first.id], {}).status).toBe(422)
  })
})
