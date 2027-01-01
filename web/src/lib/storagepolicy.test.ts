import { describe, expect, it } from 'vitest'
import type { DiskCrypt, RulesView, Verdict } from './storagepolicy'

;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }
;(globalThis as any).window ??= { addEventListener() {} }
const { rulesDemo, resetRulesDemo } = await import('./demo/storagepolicy')
const { demands, problemText, ruleProblem, serviceProblem } = await import('./storagepolicy')
const w = await import('./demo/world')

const call = (method: string, path: string, body?: unknown) => {
  const r = rulesDemo(method, path.split('/'), body)!
  return { status: r.status, body: r.body ? JSON.parse(r.body) : undefined }
}

describe('storage rules', () => {
  it('says what a rule asks for and what is missing', () => {
    expect(demands({ id: 'a', name: 'x', copies: 2, encrypted: true, maxIops: 500 })).toEqual(['2 copies', 'encrypted', 'at most 500 IOPS'])
    expect(ruleProblem({ name: '' })).not.toBe('')
    expect(ruleProblem({ name: 'x' })).not.toBe('')
    expect(ruleProblem({ name: 'x', copies: 1 })).not.toBe('')
    expect(ruleProblem({ name: 'x', minIops: 900, maxIops: 100 })).not.toBe('')
    expect(ruleProblem({ name: 'x', encrypted: true })).toBe('')
    expect(problemText({ pool: 'default' } as Verdict, { kind: 'copies', text: '' })).toContain('default')
  })
  it('asks for what a key service needs', () => {
    expect(serviceProblem({ name: 'v', kind: 'kv', address: 'http://v', token: 'x' })).not.toBe('')
    expect(serviceProblem({ name: 'v', kind: 'kv', address: 'https://v', token: 'x' })).toBe('')
    expect(serviceProblem({ name: 'v', kind: 'transit', address: 'https://v', roleId: 'r' })).not.toBe('')
    expect(serviceProblem({ name: 'v', kind: 'kmip', address: 'kms:5696', caCert: 'a', clientCert: 'b' })).not.toBe('')
  })
})

describe('the demo', () => {
  it('judges, corrects and forgets rules', () => {
    resetRulesDemo()
    let v: RulesView = call('GET', 'storage/rules').body
    const bad = v.verdicts.find((x) => x.violations?.some((y) => y.fix?.action === 'limit'))!
    expect(call('POST', 'storage/rules-fix', { machine: bad.machine, target: bad.target, kind: 'limit' }).status).toBe(204)
    v = call('GET', 'storage/rules').body
    expect(v.verdicts.find((x) => x.machine === bad.machine)!.violations!.some((y) => y.kind === 'limit')).toBe(false)
    expect(call('DELETE', 'storage/rules/' + bad.rule).status).toBe(204)
    v = call('GET', 'storage/rules').body
    expect(v.assignments.some((a) => a.rule === bad.rule)).toBe(false)
  })
  it('encrypts only a machine that is off', () => {
    resetRulesDemo()
    const on = w.machines.find((m) => m.state === 'running' && !m.template)!
    const off = w.machines.find((m) => m.state === 'shutoff' && !m.template)!
    expect(call('POST', `domains/${on.uuid}/encryption`, { target: 'vda', encrypt: true }).status).toBe(409)
    const target = (call('GET', `domains/${off.uuid}/encryption`).body.disks as DiskCrypt[])[0].target
    expect(call('POST', `domains/${off.uuid}/encryption`, { target, encrypt: true }).status).toBe(202)
    const d: DiskCrypt = call('GET', `domains/${off.uuid}/encryption`).body.disks[0]
    expect(d.key?.state).toBe('active')
    expect(call('DELETE', `domains/${off.uuid}/encryption/${target}/old`).status).toBe(409)
    expect(call('POST', `domains/${off.uuid}/encryption/${target}/undo`).status).toBe(204)
    expect(call('GET', `domains/${off.uuid}/encryption`).body.disks[0].key).toBeUndefined()
  })
  it('refuses what needs a real host', () => {
    expect(call('POST', 'disk-keys/services', { name: 'v', kind: 'kv' }).status).toBe(422)
    expect(call('POST', 'disk-keys/export', { password: 'long enough for it' }).status).toBe(422)
  })
})
