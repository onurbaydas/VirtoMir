import { describe, expect, it } from 'vitest'

// The client imports the router, which reads browser globals.
;(globalThis as any).window = { addEventListener: () => {} }
;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }

const { whyNot, words } = await import('./gpuwork')
const { gpuWorkDemo } = await import('./demo/gpuwork')
const w = await import('./demo/world')

const call = (host: string, method: string, path: string, body?: unknown) => {
  const r = gpuWorkDemo(host, method, path.split('/'), body, (_k, title, _ms, done) => (done?.(), { title }))
  return { status: r.status, json: r.body && r.type === 'application/json' ? JSON.parse(r.body) : r.body }
}

describe('GPU work', () => {
  it('reads a command as it is typed', () => {
    expect(words(`python train.py --name "my run" 'a b' x`)).toEqual(['python', 'train.py', '--name', 'my run', 'a b', 'x'])
    expect(words('  ')).toEqual([])
  })
  it('says why a card cannot be used', () => {
    expect(whyNot({ why: 'a machine has it', machine: 'win11' } as never)).toBe('The machine win11 has it')
    expect(whyNot({ why: 'something new' } as never)).toBe('something new')
  })
  it('the demo steps aside for a job and refuses what no card can do', () => {
    const h = w.SELF.id
    expect(call(h, 'GET', 'models').json.state).toBe('running')
    expect(call(h, 'POST', 'gpu/jobs', { image: 'x', gpus: 4, minCardMiB: 0 }).status).toBe(422)
    const j = call(h, 'POST', 'gpu/jobs', { image: 'docker.io/a/b:1', gpus: 1, minCardMiB: 0 }).json
    expect(j).toMatchObject({ name: 'b', state: 'running' })
    expect(call(h, 'GET', 'models').json.state).toBe('stepped-aside')
    expect(call(h, 'DELETE', `gpu/jobs/${j.id}`).status).toBe(204)
    expect(call(h, 'GET', 'models').json.state).toBe('running')
  })
})
