import { describe, expect, it, vi } from 'vitest'
vi.mock('./router.svelte', () => ({ router: {} }))
import { deviceLink, exceptions, exitLacks, gatewayLacks, memberState, missing, netsOf, newProxy, sent, serviceLacks, shareable, type Caught, type Health, type PrivateNetwork, type Proxy, type ServerServices, type Service } from './connect'

const net = { members: [{ server: 'a' }, { server: 'b' }, { server: 'c' }], devices: [] } as unknown as PrivateNetwork
const link = (from: string, to: string, up: boolean, seen = '') => ({ from, to, up, seen, receivedBytes: 0, sentBytes: 0 })

describe('connections', () => {
  it('says what a proxy lacks, one thing at a time', () => {
    const p = newProxy('host')
    expect(missing(newProxy(''), [])).toBe('server')
    expect(missing(p, [])).toBe('domain')
    p.domains = [' Shop.example.com ']
    expect(missing(p, [])).toBe('backend')
    p.backends = [{ address: '', machine: 'uuid', port: 80 }]
    expect(missing(p, [])).toBe('email')
    p.email = 'me@example.com'
    expect(missing(p, [])).toBe('')
    p.users = [{ name: 'ali' }]
    expect(missing(p, [])).toBe('password')
    expect(missing(p, ['ali'])).toBe('')
    p.https = 'files'
    expect(missing(p, ['ali'])).toBe('certificate')
  })
  it('sends neither empty rows nor what the daemon writes', () => {
    const p = { ...newProxy('host'), domains: ['A.b', ''], headers: [{ name: '', value: 'x' }], users: [{ name: ' ' }], forward: { url: ' ' }, last: { at: '', status: 200, millis: 1 }, backends: [{ machine: 'u', address: '10.0.0.9', port: 80 }] }
    const s = sent(p)
    expect(s.domains).toEqual(['a.b'])
    expect(s.headers).toEqual([])
    expect(s.users).toEqual([])
    expect(s.forward).toBeNull()
    expect('last' in s).toBe(false)
    expect(s.backends[0].address).toBe('') // the daemon finds the machine itself
  })
  it('counts links of members only', () => {
    const h: Health = { links: [link('a', 'b', true, '2026-01-02'), link('a', 'c', false), link('a', 'phone', true), link('b', 'a', true)], down: { c: 'gone' } }
    expect(memberState(net, h, 'a')).toEqual({ up: 1, of: 2, error: '', seen: '2026-01-02' })
    expect(memberState(net, h, 'c').error).toBe('gone')
    expect(memberState(net, undefined, 'a').of).toBe(0)
    expect(deviceLink(h, { id: 'phone', gateway: 'a' } as never)?.up).toBe(true)
  })
  it('offers a server’s own networks', () => {
    const r = (network: string, device: string, direct = true) => ({ network, device, direct })
    expect(shareable({ routes: [r('192.168.1.0/24', 'eth0'), r('172.17.0.0/16', 'docker0'), r('10.9.0.0/24', 'eth0', false), r('10.86.0.0/24', 'vwg1')] } as never)).toEqual(['192.168.1.0/24'])
  })
})

describe('the demo', async () => {
  const { connectDemo } = await import('./demo/connect')
  const here = [{ id: 'host', name: 'a', address: '192.0.2.10' }, { id: 'vm-1', name: 'b', address: '192.0.2.30' }, { id: 'vm-2', name: 'c', address: '192.0.2.31' }]
  it('keeps what was changed', () => {
    connectDemo(here, 'POST', ['networks'], { name: 'N', cidr: '', hub: '', members: [{ server: 'host', endpoint: 'x' }, { server: 'vm-2', endpoint: '' }] })!.job!.run()
    const all = connectDemo(here, 'GET', [], null)!.json as { networks: PrivateNetwork[] }
    const n = all.networks[1]
    expect(n.members.map((m) => m.address)).toEqual(['10.86.1.1', '10.86.1.2'])
    const d = connectDemo(here, 'POST', ['networks', n.id, 'devices'], { name: 'Phone', gateway: 'host', full: true, days: 0 })!.json as { device: { id: string }; text: string }
    expect(d.text).toContain('0.0.0.0/0')
    expect(connectDemo(here, 'DELETE', ['networks', n.id, 'devices', d.device.id], null)!.status).toBe(204)
    expect(n.devices).toEqual([])
    expect(connectDemo(here, 'GET', ['networks', n.id, 'health'], null)!.status).toBe(200)
  })
  it('keeps each exception of the firewall once', () => {
    const one = exceptions([], 942100, ['/search', '/login'])
    expect(one).toEqual([{ rule: 942100, path: '/search' }, { rule: 942100, path: '/login' }])
    expect(exceptions([...one, { rule: 930120 }], 942100, ['/login', '/a'])).toHaveLength(4)
    expect(exceptions([...one, { rule: 930120 }], 942100, [])).toEqual([{ rule: 930120 }, { rule: 942100 }])
    expect(exceptions([{ rule: 942100 }], 942100, ['/a'])).toHaveLength(2)
  })
  it('the demo shows what the firewall found until it is excepted', () => {
    const p = (connectDemo(here, 'GET', [], null)!.json as { proxies: Proxy[] }).proxies[0]
    const rules = () => (connectDemo(here, 'GET', ['proxies', p.id, 'caught'], null)!.json as Caught).catches.map((c) => c.rule)
    expect(rules()).toContain(941160)
    p.fine = [{ rule: 941160 }]
    expect(rules()).not.toContain(941160)
    p.guard = ''
    expect(connectDemo(here, 'GET', ['proxies', p.id, 'caught'], null)!.status).toBe(409)
  })
  it('says what a tunnel to another firewall lacks', () => {
    const g = { id: '', name: 'Ankara', server: 'host', address: '203.0.113.5', peer: '198.51.100.9', ours: ['10.0.0.0/24'], theirs: netsOf('192.168.70.0/24, 192.168.71.5\n') }
    expect(gatewayLacks(g)).toBe('')
    expect(gatewayLacks({ ...g, theirs: ['192.168.70/24'] })).toBe('theirs')
    expect(gatewayLacks({ ...g, peer: '' })).toBe('peer')
    expect(gatewayLacks({ ...g, peer: '', peerId: 'branch.example.com' })).toBe('')
    expect(gatewayLacks({ ...g, key: '1234567' })).toBe('key')
  })
  it('the demo keeps no key and hides the other side', () => {
    const a = connectDemo(here, 'PUT', ['gateways'], { id: '', name: 'X', server: 'host', ours: ['10.0.0.0/24'], theirs: ['10.1.0.0/24'], key: 'secretsecret' })!
    a.job!.run()
    const all = (connectDemo(here, 'GET', [], null)!.json as { gateways: { id: string; name: string }[] }).gateways
    expect(JSON.stringify(all)).not.toContain('secretsecret')
    const x = all.find((g) => g.name === 'X')!
    expect(connectDemo(here, 'GET', ['gateways', x.id], null)!.json).toMatchObject({ up: 0, what: 'silent' })
    expect(connectDemo(here, 'GET', ['gateways', x.id, 'other-side'], null)!.status).toBe(422)
  })
  it('the demo lets a server with a key in, and waits for one without', () => {
    const put = (server: string, key?: string) => connectDemo(here, 'PUT', ['tailnets'], { server, routes: [], key })!.job!.run()
    const state = (server: string) => (connectDemo(here, 'GET', ['tailnets', server], null)!.json as { state: string }).state
    put(here[1].id)
    expect(state(here[1].id)).toBe('NeedsLogin')
    put(here[1].id, 'tskey-auth-demo1234')
    expect(state(here[1].id)).toBe('Running')
    expect(JSON.stringify(connectDemo(here, 'GET', [], null)!.json)).not.toContain('tskey')
  })
  it('says what a service lacks, and the demo keeps one service per port', () => {
    const x: Service = { id: '', name: 'DB', server: here[0].id, port: 3306, balance: 'spare', backends: [{ address: '10.0.0.5', port: 3306 }] }
    expect(serviceLacks(x)).toBe('')
    expect(serviceLacks({ ...x, port: 0 })).toBe('port')
    expect(serviceLacks({ ...x, backends: [{ address: ' ', port: 3306 }] })).toBe('backend')
    expect(serviceLacks({ ...x, partner: x.server, address: '10.0.0.3' })).toBe('shared')
    expect(serviceLacks({ ...x, partner: here[1].id, address: '' })).toBe('shared')
    expect(serviceLacks({ ...x, partner: here[1].id, address: '10.0.0.3' })).toBe('')
    connectDemo(here, 'PUT', ['services'], x)!.job!.run()
    expect(connectDemo(here, 'PUT', ['services'], { ...x, protocol: 'udp' })!.status).toBe(202)
    expect(connectDemo(here, 'PUT', ['services'], x)!.status).toBe(409)
    const first = connectDemo(here, 'GET', ['services', here[0].id], null)!.json as ServerServices
    expect(Object.keys(first.services)).toHaveLength(3)
    expect(first.has).toEqual(['192.168.50.250'])
    expect((connectDemo(here, 'GET', ['services', here[1].id], null)!.json as ServerServices).has).toEqual([])
  })
  it('lets nobody out without saying who may', () => {
    const x = { server: here[1].id, port: 1080, allow: [] as string[] }
    expect(exitLacks(x)).toBe('allow')
    expect(exitLacks({ ...x, port: 0 })).toBe('port')
    expect(connectDemo(here, 'PUT', ['exits'], x)!.status).toBe(422)
    connectDemo(here, 'PUT', ['exits'], { ...x, allow: ['10.0.0.0/24'] })!.job!.run()
    expect(connectDemo(here, 'GET', ['exits', here[1].id], null)!.json).toMatchObject({ running: true })
  })
  it('says what needs a real host', () => {
    expect(connectDemo(here, 'POST', ['tunnels'], {})!.status).toBe(422)
    expect(connectDemo(here, 'GET', ['nonsense'], {})).toBeUndefined()
  })
})
