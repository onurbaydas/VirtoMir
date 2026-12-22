<script lang="ts">
  // S3 buckets for projects: the object storage they are on, and each bucket with its key.
  import Copy from '@lucide/svelte/icons/copy'
  import KeyRound from '@lucide/svelte/icons/key-round'
  import Plus from '@lucide/svelte/icons/plus'
  import Trash from '@lucide/svelte/icons/trash'
  import { api, errorText, type Project } from '../api'
  import { formatBytes, plural } from '../format'
  import { t } from '../i18n.svelte'
  import { session } from '../session.svelte'
  import { bucketName, storage, type EndpointKind, type S3Bucket, type S3Endpoint, type S3Key } from '../storage'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  let { open = $bindable() }: { open: boolean } = $props()

  const KINDS: Record<EndpointKind, string> = { rgw: t('Ceph object gateway (RGW)'), minio: 'MinIO', s3: t('Another S3 server') }
  let admin = $derived(session.can('admin'))
  let buckets = $state<S3Bucket[] | null>(null)
  let set = $state(false)
  let kind = $state<EndpointKind | ''>('')
  let projects = $state<Project[]>([])
  let error = $state('')
  let busy = $state(false)
  let ep = $state<S3Endpoint | null>(null)
  let form = $state<{ project: string; name: string; quotaGiB: number; locked: boolean } | null>(null)
  let key = $state<S3Key | null>(null)
  let usage = $state<Record<string, string>>({})

  async function load() {
    try {
      const r = await storage.buckets()
      ;[buckets, set, kind, error] = [r.buckets, r.set, r.kind, '']
      projects = await api.projects()
      for (const b of r.buckets)
        void storage.bucketUsage(b.name)
          .then((u) => (usage[b.name] = `${u.more ? '> ' : ''}${formatBytes(u.bytes)} · ${plural(u.objects, 'object')}`))
          .catch(() => {})
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    if (open) void load()
  })
  async function act(fn: () => Promise<unknown>, title: string): Promise<boolean> {
    busy = true
    error = ''
    try {
      await fn()
      toasts.push({ kind: 'info', title })
      await load()
      return true
    } catch (e) {
      error = errorText(e)
      return false
    } finally {
      busy = false
    }
  }
  async function editEndpoint() {
    const e = await storage.endpoint().catch(() => null)
    ep = e?.set ? { ...e, secretKey: '' } : { kind: 'rgw', url: '', region: '', accessKey: '', secretKey: '' }
  }
  function add() {
    const p = projects[0]?.id ?? ''
    form = { project: p, name: bucketName(p, (buckets ?? []).map((b) => b.name)), quotaGiB: 0, locked: false }
  }
  async function showKey(b: S3Bucket) {
    try {
      key = await storage.bucketKey(b.name)
    } catch (e) {
      error = errorText(e)
    }
  }
  const copy = (s: string) => navigator.clipboard.writeText(s).then(() => toasts.push({ kind: 'info', title: t('Copied') }))
  const projectName = (id: string) => projects.find((p) => p.id === id)?.name ?? id
</script>

<Dialog bind:open title={t('S3 buckets')} subtitle={t('Object storage for projects: backups and applications')} width={760}>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if ep}
    <form id="s3-endpoint" class="form" onsubmit={async (e) => { e.preventDefault(); if (await act(() => storage.setEndpoint(ep!), t('Object storage saved'))) ep = null }}>
      <label class="ui-field"><span class="label">{t('Server')}</span>
        <select class="ui-input" bind:value={ep.kind}>{#each Object.entries(KINDS) as [k, label] (k)}<option value={k}>{label}</option>{/each}</select>
        <span class="hint">{ep.kind === 's3' ? t('VirtoMir makes the buckets; their keys and limits are made on the server.') : t('Each bucket gets a user and key of its own that reach nothing else.')}</span></label>
      <div class="row2">
        <label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input mono" type="url" bind:value={ep.url} placeholder={ep.kind === 'minio' ? 'http://10.0.0.5:9000' : 'https://s3.example.com'} required /></label>
        <label class="ui-field"><span class="label">{t('Region')}</span><input class="ui-input mono" bind:value={ep.region} placeholder="us-east-1" /></label>
      </div>
      <div class="row2">
        <label class="ui-field"><span class="label">{t('Access key')}</span><input class="ui-input mono" bind:value={ep.accessKey} required /></label>
        <label class="ui-field"><span class="label">{t('Secret key')}</span><input class="ui-input mono" type="password" bind:value={ep.secretKey} placeholder={set ? t('unchanged') : ''} required={!set} autocomplete="off" /></label>
      </div>
      {#if ep.kind === 'rgw'}<span class="hint">{t('The key belongs to a gateway user that may manage others:')} <span class="mono">radosgw-admin user create --uid=virtomir --display-name=VirtoMir --caps="users=*;buckets=*"</span></span>{/if}
    </form>
  {:else if form}
    <form id="s3-bucket" class="form" onsubmit={async (e) => { e.preventDefault(); if (await act(() => storage.createBucket({ ...form!, quotaGiB: Number(form!.quotaGiB) || 0 }), t('Bucket created'))) form = null }}>
      <div class="row2">
        <label class="ui-field"><span class="label">{t('Project')}</span>
          <select class="ui-input" bind:value={form.project} onchange={() => (form!.name = bucketName(form!.project, (buckets ?? []).map((b) => b.name)))} required>
            {#each projects as p (p.id)}<option value={p.id}>{p.name}</option>{/each}
          </select></label>
        <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" bind:value={form.name} pattern="[a-z0-9][a-z0-9\-]+[a-z0-9]" minlength="3" maxlength="63" required /></label>
      </div>
      {#if kind !== 's3'}
        <label class="ui-field"><span class="label">{t('Size limit (GiB)')}</span><input class="ui-input" type="number" min="0" bind:value={form.quotaGiB} /><span class="hint">{t('0 = no limit')}</span></label>
      {/if}
      <label class="ui-switch"><input type="checkbox" bind:checked={form.locked} /> {t('Object Lock: backups can be kept from being deleted early (only now, not later)')}</label>
    </form>
  {:else if buckets === null}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else if !set}
    <p>{t('Name the object storage once: a Ceph gateway, MinIO or another S3 server. Then each project can get buckets of its own.')}</p>
  {:else if !buckets.length}
    <p class="muted">{t('No buckets yet.')}</p>
  {:else}
    <table class="tbl">
      <thead><tr><th>{t('Name')}</th><th>{t('Project')}</th><th>{t('Used')}</th><th></th></tr></thead>
      <tbody>
        {#each buckets as b (b.name)}
          <tr>
            <td class="mono">{b.name}{#if b.locked} <span class="chip">{t('locked')}</span>{/if}</td>
            <td>{projectName(b.project)}</td>
            <td class="num">{usage[b.name] ?? '—'}{#if b.quotaGiB} {t('of {n} GiB', { n: b.quotaGiB })}{/if}</td>
            <td class="act">
              {#if b.hasKey}<button class="ui-btn sm ghost" onclick={() => showKey(b)}><KeyRound size={14} /> {t('Key')}</button>{/if}
              {#if admin}<ConfirmButton label={t('Delete')} confirm={t('Delete this bucket?')} icon={Trash} run={() => act(() => storage.deleteBucket(b.name), t('Bucket deleted'))} />{/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
    {#if key}
      <dl class="key">
        {#each [[t('Address'), key.endpoint], [t('Bucket'), key.bucket], [t('Access key'), key.accessKey], [t('Secret key'), key.secretKey]] as [label, v] (label)}
          <dt>{label}</dt><dd class="mono">{v} <button class="ui-btn sm ghost" aria-label={t('Copy')} onclick={() => copy(v)}><Copy size={13} /></button></dd>
        {/each}
      </dl>
    {/if}
  {/if}
  {#snippet footer()}
    {#if ep}
      <button class="ui-btn ghost" onclick={() => (ep = null)}>{t('Cancel')}</button>
      <button class="ui-btn primary" form="s3-endpoint" disabled={busy}>{busy ? t('Checking…') : t('Save')}</button>
    {:else if form}
      <button class="ui-btn ghost" onclick={() => (form = null)}>{t('Cancel')}</button>
      <button class="ui-btn primary" form="s3-bucket" disabled={busy || !form.project}>{busy ? t('Creating…') : t('Create bucket')}</button>
    {:else if admin}
      <button class="ui-btn ghost" onclick={editEndpoint}>{set ? t('Object storage…') : t('Set up object storage')}</button>
      {#if set}<button class="ui-btn primary" disabled={!projects.length} title={projects.length ? undefined : t('Make a project first')} onclick={add}><Plus size={14} /> {t('New bucket')}</button>{/if}
    {/if}
  {/snippet}
</Dialog>

<style>
  .row2 {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
  }
  .tbl {
    width: 100%;
    border-collapse: collapse;
  }
  .tbl th,
  .tbl td {
    padding: 6px 8px;
    text-align: left;
    border-bottom: 1px solid var(--border);
  }
  .act {
    display: flex;
    gap: 6px;
    justify-content: flex-end;
  }
  .key {
    display: grid;
    grid-template-columns: max-content 1fr;
    gap: 6px 14px;
    margin-top: 14px;
  }
  .key dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
</style>
