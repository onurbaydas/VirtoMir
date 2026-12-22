// Pools on btrfs, CephFS and LINSTOR, and S3 buckets for projects. Mirrors
// internal/api/storagebackends.go and buckets.go.
import { api } from './api'
import { list } from './reply'

const enc = encodeURIComponent

export type BackendKind = 'btrfs' | 'cephfs' | 'linstor'

export interface LinstorPool {
  name: string
  provider: string
  nodes: string[]
  totalBytes: number
  freeBytes: number
}

export interface StorageBackends {
  /** Where btrfs file systems are mounted. */
  btrfs: string[]
  linstor: { installed: boolean; nodes: string[]; thisNode: boolean; storagePools: LinstorPool[]; error?: string }
  cephfs: { managed: boolean; fileSystems: string[]; error?: string }
}

export type EndpointKind = 'rgw' | 'minio' | 's3'

export interface S3Endpoint {
  kind: EndpointKind
  url: string
  region?: string
  accessKey: string
  secretKey?: string
  set?: boolean
}

export interface S3Bucket {
  name: string
  project: string
  quotaGiB?: number
  locked?: boolean
  created: string
  url: string
  hasKey: boolean
}

export interface S3Key {
  endpoint: string
  region: string
  bucket: string
  accessKey: string
  secretKey: string
}

export const storage = {
  backends: async (): Promise<StorageBackends> => {
    const b = await api.get<StorageBackends>('/api/v1/storage/backends')
    return {
      btrfs: list(b?.btrfs),
      linstor: { ...b.linstor, nodes: list(b.linstor?.nodes), storagePools: list(b.linstor?.storagePools) },
      cephfs: { ...b.cephfs, fileSystems: list(b.cephfs?.fileSystems) },
    }
  },
  endpoint: () => api.get<S3Endpoint>('/api/v1/s3/endpoint'),
  setEndpoint: (e: S3Endpoint) => api.put<void>('/api/v1/s3/endpoint', e),
  removeEndpoint: () => api.delete<void>('/api/v1/s3/endpoint'),
  buckets: async () => {
    const r = await api.get<{ buckets: S3Bucket[]; set: boolean; kind: EndpointKind | '' }>('/api/v1/s3/buckets')
    return { ...r, buckets: list(r?.buckets) }
  },
  createBucket: (b: { name: string; project: string; quotaGiB?: number; locked?: boolean }) => api.post<S3Bucket>('/api/v1/s3/buckets', b),
  setQuota: (name: string, quotaGiB: number) => api.put<S3Bucket>(`/api/v1/s3/buckets/${enc(name)}`, { quotaGiB }),
  deleteBucket: (name: string) => api.delete<void>(`/api/v1/s3/buckets/${enc(name)}`),
  bucketKey: (name: string) => api.get<S3Key>(`/api/v1/s3/buckets/${enc(name)}/key`),
  bucketUsage: (name: string) => api.get<{ bytes: number; objects: number; more: boolean }>(`/api/v1/s3/buckets/${enc(name)}/usage`),
}

/** A free bucket name for a project. */
export function bucketName(project: string, taken: string[]): string {
  const base = `${project || 'project'}-data`.toLowerCase().replace(/[^a-z0-9-]+/g, '-').slice(0, 56)
  let name = base
  for (let i = 2; taken.includes(name); i++) name = `${base}-${i}`
  return name
}
