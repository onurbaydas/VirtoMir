// The demo's hosts check each other: hv-02 started a new kernel that nobody has accepted yet.
import type { HostTrust } from '../attestation'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const hex = (seed: string) => Array.from({ length: 64 }, (_, i) => ((seed.charCodeAt(i % seed.length) * (i + 7)) % 16).toString(16)).join('')
const accepted = new Set<string>()
const t0 = Date.now()
let checked = t0 - 4 * 60e3

function view(self: string) {
  const hosts = w.HOSTS.filter((h) => h.id !== self).map((h): HostTrust => {
    const base = { id: h.id, name: h.name, at: new Date(checked).toISOString(), tpm: hex(h.id), digest: hex(h.name), maker: 'Infineon Technologies AG', secureBoot: 'on', parts: [], new: [], gone: [] }
    if (h.name !== 'hv-02' || accepted.has(h.id)) return { ...base, state: 'trusted', good: base.at }
    return {
      ...base, state: 'changed', good: new Date(t0 - 3 * 3600e3).toISOString(), parts: ['kernel'],
      new: [{ part: 'kernel', text: '(hd0,gpt2)/boot/grub/grub.cfg', sum: '9a1c' }, { part: 'kernel', text: '/boot/vmlinuz-6.12.57+deb13-amd64', sum: '77d0' }],
      gone: [{ part: 'kernel', text: '(hd0,gpt2)/boot/grub/grub.cfg', sum: '04be' }, { part: 'kernel', text: '/boot/vmlinuz-6.12.48+deb13-amd64', sum: 'e1f2' }],
    }
  })
  return { host: w.HOSTS.find((h) => h.id === self)?.name ?? self, tpm: hex(self), maker: 'Infineon Technologies AG', alone: !hosts.length, hosts }
}

export function attestationDemo(host: string, method: string, parts: string[]) {
  if (parts[0] === 'domains' && parts[2] === 'attestation')
    return json({ error: 'The demo has no confidential machines; this needs a real host.' }, 422)
  if (parts[0] !== 'attestation') return null
  if (parts.length === 1 && method === 'GET') return json(view(host))
  if (parts[1] === 'check' && method === 'POST') {
    checked = Date.now()
    return json(view(host))
  }
  if (parts[1] === 'hosts' && parts[3] === 'accept' && method === 'POST') {
    accepted.add(parts[2])
    return json({ accepted: w.HOSTS.filter((h) => h.id !== parts[2]).map((h) => ({ host: h.name })), attestation: view(host) })
  }
  return json({ error: 'This needs a real host.' }, 422)
}
