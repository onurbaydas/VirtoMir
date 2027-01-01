import { describe, expect, it } from 'vitest'

// The client imports the router, which reads browser globals.
;(globalThis as any).window = { addEventListener: () => {} }
;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }

const { allowProblem, allowText, curve, missingText, partyName, placeOf, trafficMap } = await import('./flows')
const { trafficDemo } = await import('./demo/flows')

const f = (from: string, to: string, port: number, conns = 1) => ({ from, to, protocol: 'tcp', port, conns, first: '', last: '' })
const tags = [
  { id: 'all', name: 'All', machines: [], members: ['w1', 'w2', 'd'] },
  { id: 'web', name: 'Web', machines: [], members: ['w1', 'w2'] },
]

describe('traffic map', () => {
  it('folds addresses outside and machines by their smallest tag', () => {
    expect(placeOf('a:9.9.9.9', tags, false)).toBe('outside')
    expect(placeOf('m:w1', tags, true)).toBe('t:web')
    expect(placeOf('m:w1', tags, false)).toBe('m:w1')
    const g = trafficMap([f('a:9.9.9.9', 'm:w1', 443, 5), f('a:8.8.8.8', 'm:w2', 443), f('m:w1', 'm:d', 5432), f('m:w1', 'm:w2', 80)], { d: 'db' }, tags, true)
    expect(g.nodes.map((n) => n.label).sort()).toEqual(['All', 'Outside', 'Web'])
    expect(g.edges).toHaveLength(2) // inside one tag nothing is drawn
    expect(g.edges.find((e) => e.from === 'outside')).toMatchObject({ conns: 6, services: ['tcp 443'], width: 6 })
  })
  it('keeps the busiest and folds the rest', () => {
    const many = Array.from({ length: 50 }, (_, i) => f(`m:${i}`, 'host', 22, 100 - i))
    const g = trafficMap(many, {}, [], false, 900, 400, 10)
    expect(g.nodes).toHaveLength(10)
    expect(g.nodes.at(-1)).toMatchObject({ kind: 'rest', label: '42 more' })
    for (const n of g.nodes) expect(n.x > 0 && n.x < 900 && n.y > 0 && n.y < 400).toBe(true)
    expect(trafficMap([], {}, [], false).nodes).toEqual([])
    expect(curve({ x: 0, y: 0 }, { x: 100, y: 0 })).toBe('M0 0Q25 -7 50 -7Q75 -7 100 0')
  })
  it('names things', () => {
    expect(partyName('m:abc', { abc: 'web' })).toBe('web')
    expect(partyName('a:fd00::1', {})).toBe('fd00::1')
    expect(missingText({ id: 'new', text: 'as told' })).toBe('as told')
    expect(allowText({ from: 'tag:web', protocol: 'tcp', ports: '5432' }, tags)).toBe('tag Web → tcp 5432')
    expect(allowProblem({ from: 'any', protocol: 'tcp', ports: '90-80' })).not.toBe('')
    expect(allowProblem({ from: 'x', protocol: 'tcp' })).not.toBe('')
    expect(allowProblem({ from: '10.0.0.0/8', protocol: 'tcp', ports: '80-90' })).toBe('')
  })
})

describe('traffic demo', () => {
  const host = 'a1b2c3d4e5f60718'
  const call = (method: string, path: string, body?: unknown) => {
    const u = new URL('http://demo/' + path)
    const r = trafficDemo(host, method, u.pathname.split('/').filter(Boolean), u.searchParams, body)
    return { status: r.status, json: r.body ? JSON.parse(r.body) : null }
  }
  it('finds attacks once it looks for them, and keeps rules quiet', async () => {
    const { attacksOn } = await import('./demo/flows')
    expect(call('GET', 'attacks').json).toMatchObject({ on: false, found: [] })
    attacksOn(host)
    const x = call('GET', 'attacks').json
    expect(x.found.some((a: any) => a.fromMachine)).toBe(true)
    const a = x.found[0]
    expect(call('PUT', 'attacks/quiet', { rule: a.rule, address: a.from }).json.found).toHaveLength(x.found.length - 1)
    expect(call('PUT', 'attacks/quiet', { rule: a.rule, address: a.from, heard: true }).json.quiet).toEqual([])
    expect(call('DELETE', 'attacks').json.found).toEqual([])
    expect(call('POST', 'attacks/off').json.on).toBe(false)
  })
  it('shows what a segment would block before it is in force, and undoes it', async () => {
    const w = await import('./demo/world')
    const o = call('GET', '').json
    const db = w.machines.find((m) => m.uuid === o.tags.find((x: any) => x.id === 'db').members[0])!
    expect(call('GET', 'flows').json.flows.length).toBeGreaterThan(3)
    expect(o.segments[0]).toMatchObject({ tag: 'db', mode: 'watch' })
    const no = call('POST', 'segments/db/enforce', {})
    expect(no.status).toBe(409)
    expect(no.json.blocked.length).toBe(o.segments[0].blocks)
    expect(call('POST', 'segments/db/enforce', { confirmed: true }).json.trial.seconds).toBeGreaterThan(0)
    expect(db.firewall.defaultIn).toBe('drop')
    expect(call('POST', `proposals/${db.uuid}/apply`, { rules: [{}] }).status).toBe(409)
    expect(call('POST', 'trial/undo').json.segments[0].mode).toBe('watch')
    expect(db.firewall.defaultIn).toBe('accept')
    const p = call('GET', `proposals/${db.uuid}`).json
    expect(p.rules.length).toBeGreaterThan(0)
    expect(call('GET', `explain?from=outside&to=${db.uuid}&protocol=tcp&port=5432`).json.verdict).toBe('blocked')
  })
})
