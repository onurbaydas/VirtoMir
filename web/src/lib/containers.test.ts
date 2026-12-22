import { describe, expect, it } from 'vitest'

;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }
;(globalThis as any).window ??= { addEventListener() {} }
const { actionsFor, joinCommand, nameFor, portText, specProblem, splitCommand, stacks, } = await import('./containers')
type Container = import('./containers').Container
type ContainerSpec = import('./containers').ContainerSpec

const c = (name: string, stack?: string): Container => ({ engine: 'docker', id: name, name, image: 'x', state: 'running', ports: [], stack })

describe('containers', () => {
  it('splits and joins a command like a shell', () => {
    expect(splitCommand(`sh -c "echo \\"hi\\" there" '' a\\ b`)).toEqual(['sh', '-c', 'echo "hi" there', '', 'a b'])
    expect(splitCommand('  ')).toEqual([])
    expect(splitCommand(`echo 'open`)).toBeNull()
    for (const words of [['sh', '-c', `it's "x" $y`], ['', 'a b']]) expect(splitCommand(joinCommand(words))).toEqual(words)
  })
  it('groups Compose projects before the rest', () => {
    expect(stacks([c('z'), c('b', 'shop'), c('a', 'shop'), c('m', 'blog')]).map((g) => [g.stack, g.items.map((i) => i.name)])).toEqual([['blog', ['m']], ['shop', ['a', 'b']], ['', ['z']]])
  })
  it('names a container after its image', () => {
    expect(nameFor('ghcr.io/x/App:1.2', [])).toBe('App')
    expect(nameFor('nginx', ['nginx', 'nginx-2'])).toBe('nginx-3')
    expect(nameFor('', [])).toBe('')
  })
  it('offers only what the state allows', () => {
    expect(actionsFor('running')).not.toContain('start')
    expect(actionsFor('exited')).toEqual(['start'])
    expect(actionsFor('paused')[0]).toBe('unpause')
  })
  it('writes ports', () => {
    expect(portText({ hostPort: 8080, containerPort: 80, protocol: 'tcp' })).toBe('8080 → 80')
    expect(portText({ hostIp: '127.0.0.1', hostPort: 53, containerPort: 53, protocol: 'udp' })).toBe('127.0.0.1:53 → 53/udp')
    expect(portText({ containerPort: 80, protocol: 'tcp' })).toBe('80')
  })
  it('says what is wrong with a new container', () => {
    const s: ContainerSpec = { name: 'web', image: 'nginx', command: [], env: ['A=1'], ports: [{ hostPort: 80, containerPort: 80, protocol: 'tcp' }], mounts: [{ type: 'volume', source: 'data', target: '/data' }], network: '', restart: 'no', memoryMiB: 0, cpus: 0 }
    const host = { memoryMiB: 1024, cpus: 4 }
    const check = (x: Partial<ContainerSpec>, taken: string[] = []) => specProblem({ ...s, ...x }, taken, host)
    expect(check({})).toBe('')
    expect(check({ image: '' })).toBe('image')
    expect(check({ name: '-x' })).toBe('name')
    expect(check({}, ['web'])).toBe('taken')
    expect(check({ memoryMiB: 2048 })).toBe('memory')
    expect(check({ cpus: 5 })).toBe('cpus')
    expect(check({ env: ['nope'] })).toBe('env')
    expect(check({ ports: [{ hostPort: NaN, containerPort: 80, protocol: 'tcp' }] })).toBe('ports')
    expect(check({ ports: [...s.ports, ...s.ports] })).toBe('ports-twice')
    expect(check({ mounts: [{ type: 'bind', source: 'srv', target: '/x' }] })).toBe('mounts')
    expect(check({ mounts: [{ type: 'volume', source: 'data', target: '/' }] })).toBe('mounts')
  })
})
