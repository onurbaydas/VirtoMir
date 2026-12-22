// The demo's storage backends and S3 buckets (internal/api/storagebackends.go, buckets.go).
import type { S3Bucket, S3Endpoint } from '../storage'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const none = { status: 204, body: '', type: 'application/json' }

export const backendsDemo = () =>
  json({
    btrfs: ['/srv/btrfs'],
    linstor: { installed: true, thisNode: true, nodes: ['hv-01', 'hv-02', 'hv-03'], storagePools: [{ name: 'nvme-thin', provider: 'LVM_THIN', nodes: ['hv-01', 'hv-02', 'hv-03'], totalBytes: 11.5e12, freeBytes: 8.1e12 }] },
    cephfs: { managed: true, fileSystems: ['vms'] },
  })

let endpoint: S3Endpoint | null = { kind: 'rgw', url: 'https://s3.lab.example', region: '', accessKey: 'VIRTOMIRADMIN' }
const buckets: S3Bucket[] = [
  { name: 'prod-backups', project: 'prod', quotaGiB: 500, locked: true, created: '2026-05-04T09:12:00Z', url: 'https://s3.lab.example', hasKey: true },
]

export function bucketsDemo(method: string, rest: string[], body: any) {
  const [what, name, sub] = rest
  if (what === 'endpoint') {
    if (method === 'GET') return json({ kind: '', url: '', accessKey: '', ...endpoint, set: !!endpoint })
    if (method === 'DELETE') {
      if (buckets.length) return json({ error: 'there are still buckets on it' }, 409)
      endpoint = null
      return none
    }
    if (!/^https?:\/\/[^/]+/.test(body?.url ?? '')) return json({ error: 'invalid: the address is like https://s3.example.com or http://10.0.0.5:9000' }, 422)
    endpoint = { ...body, secretKey: undefined }
    return none
  }
  if (!name) {
    if (method === 'GET') return json({ buckets, set: !!endpoint, kind: endpoint?.kind ?? '' })
    if (!endpoint) return json({ error: 'invalid: set up the object storage first' }, 422)
    if (!/^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/.test(body?.name ?? '')) return json({ error: "invalid: a bucket's name is 3 to 63 lower-case letters, digits and dashes" }, 422)
    if (buckets.some((b) => b.name === body.name)) return json({ error: `exists: a bucket ${body.name} exists already` }, 409)
    const b: S3Bucket = { name: body.name, project: body.project, quotaGiB: body.quotaGiB || undefined, locked: !!body.locked, created: new Date().toISOString(), url: endpoint.url, hasKey: endpoint.kind !== 's3' }
    buckets.push(b)
    return json(b, 201)
  }
  const i = buckets.findIndex((b) => b.name === name)
  if (i < 0) return json({ error: `no bucket ${name}` }, 404)
  if (sub === 'key') return json({ endpoint: endpoint?.url, region: '', bucket: name, accessKey: 'DEMO4K7XQ2', secretKey: 'demo-secret-not-real' })
  if (sub === 'usage') return json(i ? { bytes: 0, objects: 0, more: false } : { bytes: 187.4e9, objects: 1432, more: false })
  if (method === 'DELETE') {
    if (!i) return json({ error: `invalid: ${name} still has objects in it; delete those first` }, 422)
    buckets.splice(i, 1)
    return none
  }
  buckets[i].quotaGiB = body?.quotaGiB || undefined
  return json(buckets[i])
}
