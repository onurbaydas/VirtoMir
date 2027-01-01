// The demo's offered disks: one is there, others can be made; nothing leaves the browser.
import type { Export, ExportWish } from '../nvmeexports'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: v === undefined ? '' : JSON.stringify(v), type: 'application/json' })
const sorry = (error: string, status = 422) => json({ error }, status)
const nqn = (id: string) => `nqn.2014-08.org.nvmexpress:uuid:${id}`
const uuid = (n: number) => `5c0e7a1e-0000-4000-8000-${String(n).padStart(12, '0')}`
const all = new Map<string, (Export & { host: string })[]>()
let seq = 1

function of(host: string) {
  if (!all.has(host)) all.set(host, [])
  return all.get(host)!
}
const first = w.HOSTS[0]
of(first.id).push({
  host: first.id, id: uuid(1), name: 'scratch', nqn: nqn(uuid(1)), pool: 'default', volume: 'nvme-scratch', sizeBytes: 200 * 2 ** 30, address: '10.10.0.11', port: 4420, live: true,
  guests: [{ nqn: nqn(uuid(900)), name: w.HOSTS[1].name, member: w.HOSTS[1].id }],
})

export function nvmeExportsDemo(host: string, method: string, parts: string[], q: URLSearchParams, body: unknown) {
  if (parts[1] !== 'nvme' || parts[2] !== 'exports') return undefined
  const list = of(host)
  if (parts.length === 3 && method === 'GET')
    return json({ exports: list, addresses: [{ address: `10.10.0.1${w.HOSTS.findIndex((h) => h.id === host) + 1}`, interface: 'storage0' }] })
  if (parts.length === 3 && method === 'POST') {
    const b = body as ExportWish
    if (list.some((e) => e.name === b.name)) return sorry(`${b.name} is offered already.`)
    if (!b.members.length && !b.others.length) return sorry('invalid: choose who may connect')
    const id = uuid(++seq)
    const members = w.HOSTS.filter((h) => b.members.includes(h.id))
    const e = {
      host, id, name: b.name, nqn: nqn(id), pool: b.pool, volume: `nvme-${b.name}`, sizeBytes: b.sizeGiB * 2 ** 30, address: b.address, port: 4420, live: true,
      guests: [...members.map((h, i) => ({ nqn: nqn(uuid(900 + i)), name: h.name, member: h.id })), ...b.others],
    }
    list.push(e)
    return json({ export: e, results: members.map((h) => ({ host: h.name, ok: true })) }, 201)
  }
  const at = list.findIndex((e) => e.id === parts[3])
  if (at < 0) return sorry('there is no such offered disk', 404)
  const e = list[at]
  if (parts[4] === 'access' && method === 'GET') {
    const secret = 'DHHC-1:00:demodemodemodemodemodemodemodemodemodemodemodemo:'
    return json({ access: e.guests.filter((g) => !g.member).map((g) => ({ ...g, secret, command: `nvme connect -t tcp -a ${e.address} -s ${e.port} -n ${e.nqn} --dhchap-secret=${secret}` })) })
  }
  if (parts.length === 4 && method === 'DELETE') {
    if (e.name === 'scratch' && q.get('force') !== 'true') return sorry(`${w.HOSTS[1].name} uses the disk (/dev/nvme1n1 there). Delete the pool on it first.`, 409)
    list.splice(at, 1)
    return json(undefined, 204)
  }
  return sorry('This needs a real host.')
}
