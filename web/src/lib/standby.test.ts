import { describe, expect, it } from 'vitest'
import { standbyDemo } from './demo/standby'
import * as w from './demo/world'

const accounts = [{ name: 'Company AWS', kind: 'aws', copies: true, platform: 'aws@company-aws' }, { name: 'Web shop', kind: 'hetzner', copies: false, platform: 'hetzner@web-shop' }]
const call = (method: string, path: string, body?: unknown) => {
  const r = standbyDemo(w.SELF.id, method, path.split('/'), body, accounts, [], 42, (_k, title, _ms, done) => (done?.(), { title }))
  return { status: r.status, json: JSON.parse(r.body) }
}

describe('the demo of the cloud standby', () => {
  it('starts a copy, makes none meanwhile, and ends it', () => {
    const id = call('GET', 'standby').json.plans[0].machine
    expect(call('POST', `standby/plans/${id}/start`, {}).status).toBe(202)
    expect(call('GET', 'standby').json.plans[0].started.address).toBeTruthy()
    expect(call('POST', `standby/plans/${id}/copy`).status).toBe(409)
    expect(call('DELETE', `standby/plans/${id}`).status).toBe(409)
    expect(call('POST', `standby/plans/${id}/end`).status).toBe(202)
    expect(call('POST', `standby/plans/${id}/copy`).status).toBe(202)
    expect(call('GET', 'standby').json.plans[0].copies).toHaveLength(3)
    expect(call('DELETE', `standby/plans/${id}`).status).toBe(202)
  })
  it('refuses what the daemon refuses', () => {
    expect(call('PUT', `standby/plans/${w.machines.find((m) => m.host === w.SELF.id)!.uuid}`, { account: 'Web shop' }).status).toBe(422)
    expect(call('PUT', 'standby/rules', { above: 80, below: 75 }).status).toBe(422)
  })
})
