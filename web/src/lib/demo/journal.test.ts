import { describe, expect, it } from 'vitest'
import { journalDemo } from './journal'
import * as w from './world'

const db = w.machines.find((m) => m.name === 'db-01')!.uuid
const ci = w.machines.find((m) => m.name === 'ci-runner-03')!.uuid
const added: string[] = []
const call = (method: string, path: string, body?: unknown) => {
  const r = journalDemo('h1', method, path.split('/'), new URLSearchParams(), body,
    (kind, title, _ms, done) => ({ id: 'j', kind, title, state: 'running', started: '', result: done?.() || undefined }),
    (m) => (added.push(m.name), 'new'))
  return r && { status: r.status, json: r.body ? JSON.parse(r.body) : undefined }
}

describe('demo journals', () => {
  it('leaves other paths alone', () => expect(call('GET', `domains/${db}/disks`)).toBeUndefined())
  it('has a machine to go back with', () => {
    const j = call('GET', `domains/${db}/journal`)!.json.journal
    expect(j.timeline.spans.length).toBe(2)
    expect(j.timeline.bookmarks).toHaveLength(1)
    expect(call('POST', `domains/${db}/journal/back`, { at: new Date().toISOString() })!.status).toBe(409) // it runs
    expect(call('POST', `domains/${db}/journal/machine`, { name: 'db-old', at: '2020-01-01T00:00:00Z' })!.status).toBe(409)
    expect(call('POST', `domains/${db}/journal/machine`, { name: 'db-old' })!.status).toBe(202)
    expect(added).toEqual(['db-old'])
  })
  it('records another machine from now on', () => {
    expect(call('GET', `domains/${ci}/journal`)!.json.protected).toBe(false)
    expect(call('POST', `domains/${ci}/journal/bookmarks`, { name: 'x' })!.status).toBe(404)
    expect(call('PUT', `domains/${ci}/journal`, { mode: 'interval', pool: 'nas-nfs', keepHours: 24, maxGiB: 50, intervalMinutes: 5, enabled: true })!.json.state).toBe('off') // the machine is off
    expect(call('POST', `domains/${ci}/journal/bookmarks`, { name: 'x' })!.status).toBe(201)
    expect(call('DELETE', `domains/${ci}/journal`)!.status).toBe(204)
  })
  it('keeps memory too when asked', () => {
    const j = call('PUT', `domains/${db}/journal`, { mode: 'ready', pool: 'nas-nfs', keepHours: 24, maxGiB: 20, intervalMinutes: 5, intervalSeconds: 30, enabled: true })!.json
    expect(j.state).toBe('between')
    expect(j.timeline.memory).toBe(j.timeline.spans.at(-1).from)
  })
  it('says what needs a real host', () => expect(call('POST', 'journals/take', {})!.status).toBe(422))
})
