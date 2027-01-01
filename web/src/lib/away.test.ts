import { expect, it } from 'vitest'

;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }
;(globalThis as any).window ??= { addEventListener() {} }
const { awayHref, envLines, nameFrom } = await import('./away')
const { containerHref, containersHref } = await import('./containers')

it('names a deployment after its image', () => {
  expect(nameFrom('ghcr.io/me/My_App:1.2')).toBe('my-app')
  expect(nameFrom('nginx@sha256:abc')).toBe('nginx')
  expect(nameFrom('9front')).toBe('front')
})
it('opens the containers of a host elsewhere on its own page', () => {
  expect(containersHref('away-1', 'images')).toBe('/away/away-1#images')
  expect(containerHref({ engine: 'docker', id: 'x' }, 'logs', 'away-1')).toBe('/away/away-1#docker/x/logs')
  expect(containersHref('abc')).toBe('/servers/abc#containers')
  expect(awayHref('cloud-1')).toBe('/away/cloud-1')
})
it('reads variables', () => expect(envLines(' A=1 \n\nB=2')).toEqual(['A=1', 'B=2']))
