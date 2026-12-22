// The new-machine wizard's rules, kept out of the component so they can be tested.
import { t } from './i18n.svelte'

export const NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/

export interface CreateInput {
  kind: 'vm' | 'container'
  name: string
  takenNames: string[]
  vcpus: number
  memGiB: number
  source: 'iso' | 'cloud' | 'disk'
  withDisk: boolean
  iso: string
  baseImage: string
  existingDisk: string
  ciUser: string
  ciPassword: string
  ciKeys: string[]
  containersAvailable: boolean
  rootPassword: string
  /** An application container: its image and its variables, one NAME=value per line. */
  app?: { image: string; env: string; needsAddress: boolean; address: string }
  /** The host's memory in GiB; 0 while unknown. */
  hostMemGiB?: number
  /** The host's CPU threads; 0 while unknown. */
  hostCPUs?: number
}

/** What is wrong with the cloud-init settings, or '' (only for cloud images). */
export function cloudInitProblem(i: Pick<CreateInput, 'source' | 'ciUser' | 'ciPassword' | 'ciKeys'>): string {
  if (i.source !== 'cloud') return ''
  if (!/^[a-z_][a-z0-9_-]{0,31}$/.test(i.ciUser)) return t('User name: lowercase letters, digits, "_" or "-".')
  if (!i.ciPassword && i.ciKeys.length === 0) return t('Set a password or an SSH key to be able to sign in.')
  return ''
}

/** Variables typed one per line; null when a line is no NAME=value. */
export function parseEnv(text: string): Record<string, string> | null {
  const out: Record<string, string> = {}
  for (const line of text.split('\n')) {
    if (!line.trim() || line.trim().startsWith('#')) continue
    const m = /^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_.-]*)=(.*)$/.exec(line)
    if (!m) return null
    out[m[1]] = m[2]
  }
  return out
}

/** A command line split into words, with quotes. */
export function splitCommand(line: string): string[] {
  return Array.from(line.matchAll(/(?:[^\s"']+|"((?:[^"\\]|\\.)*)"|'([^']*)')+/g), (m) => m[0].replace(/"((?:[^"\\]|\\.)*)"|'([^']*)'/g, (_, d, s) => (d !== undefined ? d.replace(/\\(.)/g, '$1') : s)))
}

const IMAGE_RE = /^(?:[a-z0-9.-]+(?::\d+)?\/)?[a-z0-9]+(?:[._\/-]+[a-z0-9]+)*(?::[\w][\w.-]{0,127})?(?:@sha256:[0-9a-f]{64})?$/i

/** What is wrong with an application container's settings, or ''. */
export function appProblem(a: NonNullable<CreateInput['app']>): string {
  if (!a.image.trim()) return t('Name the image, for example nginx.')
  if (!IMAGE_RE.test(a.image.trim())) return t('That is not an image name, such as nginx or ghcr.io/owner/app:1.2.')
  if (parseEnv(a.env) === null) return t('Write each variable as NAME=value, one per line.')
  if (a.needsAddress && !/^[0-9a-f.:]+\/\d{1,3}$/i.test(a.address.trim())) return t('On a bridge the container needs a fixed address, such as 10.0.0.5/24.')
  return ''
}

/** The first thing that keeps "Create" disabled, in plain words; '' when it can be created. */
export function createBlocker(i: CreateInput): string {
  if (!i.name.trim()) return t('Give the machine a name.')
  if (!NAME_RE.test(i.name)) return t('The name may only use letters, digits, ".", "_", "+" and "-".')
  if (i.takenNames.includes(i.name)) return t('A machine with this name already exists.')
  if (i.vcpus < 1 || !(i.memGiB > 0)) return t('Give it at least one vCPU and some memory.')
  if (i.hostMemGiB && i.memGiB > i.hostMemGiB)
    return t('The host has {total} GiB of memory; give the machine at most that much.', { total: Math.floor(i.hostMemGiB * 100) / 100 })
  if (i.hostCPUs && i.vcpus > i.hostCPUs)
    return t('The host has {n} CPU threads; give the machine at most that many vCPUs.', { n: i.hostCPUs })
  if (i.kind === 'container') {
    if (!i.containersAvailable) return t('System containers are not available on this host.')
    if (i.app) return appProblem(i.app)
    if (i.rootPassword.length < 8 || /[:\u0000-\u001f]/.test(i.rootPassword)) return t('Set a root password of at least 8 characters.')
    return ''
  }
  const bootable = i.source === 'iso' ? i.withDisk || !!i.iso : i.source === 'cloud' ? !!i.baseImage : !!i.existingDisk
  if (!bootable) {
    if (i.source === 'iso') return t('Add a disk or installation media.')
    return i.source === 'cloud' ? t('Choose a cloud image.') : t('Choose the disk image to boot.')
  }
  return cloudInitProblem(i)
}
