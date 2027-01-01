import { describe, expect, it } from 'vitest'

// The client imports the router, which reads browser globals.
;(globalThis as any).window = { addEventListener: () => {} }
;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }

const { rdpFile, shortName } = await import('./desktops')
const { desktopsDemo } = await import('./demo/desktops')
const w = await import('./demo/world')

const call = (method: string, path: string, body?: unknown) => {
  const r = desktopsDemo(w.SELF.id, method, path.split('/'), body, (_k, title, _ms, done) => (done?.(), { title }))
  return { status: r.status, json: r.body ? JSON.parse(r.body) : null }
}

describe('desktops', () => {
  it('makes short names and files for remote desktop programs', () => {
    expect(shortName('Muhasebe Işık 2')).toBe('muhasebe-isik-2')
    expect(shortName('--')).toBe('')
    expect(rdpFile('10.0.0.5')).toMatch(/^full address:s:10\.0\.0\.5\r\n/)
    expect(rdpFile('fd00::5')).toContain('s:[fd00::5]')
  })
  it('the demo gives, and takes back, a desktop', () => {
    const pool = call('GET', 'desktops/mine').json.desktops.find((d: any) => d.kind === 'fresh').pool
    const first = call('POST', `desktops/mine/${pool}`).json
    expect(call('POST', `desktops/mine/${pool}`).json.uuid).toBe(first.uuid)
    expect(call('DELETE', `desktops/mine/${pool}`).status).toBe(204)
    expect(call('DELETE', `desktops/mine/${pool}`).status).toBe(404)
    expect(call('POST', 'desktops/pools', { id: 'x1', name: 'X', kind: 'fresh', template: 'no', max: 1, ready: 0 }).status).toBe(422)
  })
})
