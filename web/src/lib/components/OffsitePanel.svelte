<script lang="ts">
  import InstallFeature from './InstallFeature.svelte'
  import { t } from '../i18n.svelte'
  // Off-site copies of backups (ADR-0043): with restic, BorgBackup or Kopia, to a Proxmox
  // Backup Server, or with rclone as plain files. Scheduled backups can be copied right after
  // they are made.
  import CloudUpload from '@lucide/svelte/icons/cloud-upload'
  import CloudDownload from '@lucide/svelte/icons/cloud-download'
  import Plus from '@lucide/svelte/icons/plus'
  import X from '@lucide/svelte/icons/x'
  import { api, errorText, OFFSITE_SECRET, type OffsiteConfig, type OffsiteSnapshot, type OffsiteStatus, type OffsiteTool, type SetupFeature } from '../api'
  import { formatBytes } from '../format'
  import { track } from '../jobs'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'

  let { localIds, onchange, onready }: { localIds: Set<string>; onchange: () => void; onready?: (ready: boolean) => void } = $props()

  let admin = $derived(session.can('admin'))
  let cfg = $state<OffsiteConfig | null>(null)
  let status = $state<OffsiteStatus | null>(null)
  let configured = $derived(!!status?.configured)
  let ready = $derived(configured && !!status?.version)
  let tool = $derived<OffsiteTool>(cfg?.tool || 'restic')
  let error = $state('')
  let snaps = $state<OffsiteSnapshot[] | null>(null)
  let snapErr = $state('')
  let editing = $state(false)

  // Credentials as rows, so keys can be added and removed.
  let env = $state<{ k: string; v: string }[]>([])

  async function load() {
    try {
      const r = await api.offsite()
      cfg = r.config
      status = r.status
      env = Object.entries(r.config.env ?? {}).map(([k, v]) => ({ k, v }))
      error = ''
      onready?.(ready)
      if (ready) void loadSnaps()
    } catch (e) {
      error = errorText(e)
      onready?.(false)
    }
  }
  async function loadSnaps() {
    try {
      snaps = await api.offsiteSnapshots()
      snapErr = ''
    } catch (e) {
      snaps = null
      snapErr = errorText(e)
    }
  }
  $effect(() => {
    void load()
  })

  // Which credentials a repository type needs.
  const CREDS: Record<string, string[]> = {
    s3: ['AWS_ACCESS_KEY_ID', 'AWS_SECRET_ACCESS_KEY'],
    b2: ['B2_ACCOUNT_ID', 'B2_ACCOUNT_KEY'],
    azure: ['AZURE_ACCOUNT_NAME', 'AZURE_ACCOUNT_KEY'],
    gs: ['GOOGLE_PROJECT_ID', 'GOOGLE_APPLICATION_CREDENTIALS'],
  }
  let scheme = $derived(cfg?.repository.match(/^([a-z0-9]+):/)?.[1] ?? '')
  $effect(() => {
    if (tool === 'restic' || tool === 'kopia') for (const k of CREDS[scheme] ?? []) if (!env.some((e) => e.k === k)) env.push({ k, v: '' })
  })
  const S3 = ['S3 / MinIO / Wasabi', 's3:https://s3.eu-central-1.amazonaws.com/my-bucket/virtomir']
  const EXAMPLES: Record<OffsiteTool, string[][]> = {
    restic: [S3, ['Backblaze B2', 'b2:my-bucket:virtomir'], ['SFTP', 'sftp:backup@nas.lan:/srv/restic/virtomir'], ['REST server', 'rest:https://backup.lan:8000/virtomir'], ['Disk', '/mnt/usb/restic']],
    borg: [['Hetzner Storage Box', 'ssh://u123456@u123456.your-storagebox.de:23/./virtomir'], ['BorgBase', 'ssh://abcd1234@abcd1234.repo.borgbase.com/./repo'], ['SSH', 'backup@nas.lan:/srv/borg/virtomir'], ['Disk', '/mnt/usb/borg']],
    kopia: [S3, ['Backblaze B2', 'b2:my-bucket:virtomir'], ['SFTP', 'sftp:backup@nas.lan:/srv/kopia/virtomir'], ['Disk', '/mnt/usb/kopia']],
    pbs: [['Proxmox Backup Server', 'backup@pbs!virtomir@pbs.lan:store1']],
    rclone: [['Google Drive', 'gdrive:virtomir'], ['OneDrive', 'onedrive:virtomir'], ['Dropbox', 'dropbox:virtomir']],
  }
  const TOOLS: { id: OffsiteTool; name: string; what: string }[] = [
    { id: 'restic', name: 'restic', what: t('Encrypted and deduplicated, to nearly any storage. A good first choice.') },
    { id: 'borg', name: 'BorgBackup', what: t('Encrypted and deduplicated, over SSH to a server or storage box with Borg.') },
    { id: 'kopia', name: 'Kopia', what: t('Encrypted and deduplicated, to S3, B2, SFTP or a disk.') },
    { id: 'pbs', name: 'Proxmox Backup Server', what: t('Deduplicated on your backup server; encrypted with a key made on this host.') },
    { id: 'rclone', name: 'rclone', what: t('Plain files on Google Drive, OneDrive, Dropbox and 70 others. Not encrypted, unless the remote is of type crypt.') },
  ]
  // What VirtoMir can install itself; Kopia and Proxmox have package sources of their own.
  const FEATURE: Partial<Record<OffsiteTool, SetupFeature>> = { restic: 'offsite', borg: 'borg', rclone: 'rclone' }
  const DOCS: Partial<Record<OffsiteTool, string>> = { kopia: 'https://kopia.io/docs/installation/', pbs: 'https://pbs.proxmox.com/docs/installation.html#client-installation' }
  let lockable = $derived((tool === 'restic' || tool === 'kopia') && scheme === 's3')
  function pick(id: OffsiteTool) {
    if (!cfg || tool === id) return
    // Another tool has another repository and password.
    Object.assign(cfg, { tool: id, repository: '', password: '', immutabilityDays: 0 })
    env = []
  }

  let busy = $state('')
  async function save(e?: SubmitEvent) {
    e?.preventDefault()
    if (!cfg) return
    busy = 'save'
    try {
      const body: OffsiteConfig = { ...$state.snapshot(cfg), env: Object.fromEntries(env.filter((x) => x.k.trim()).map((x) => [x.k.trim(), x.v])) }
      const r = await api.saveOffsite(body)
      cfg = r.config
      status = r.status
      env = Object.entries(r.config.env ?? {}).map(([k, v]) => ({ k, v }))
      toasts.push({ kind: 'info', title: t('Off-site settings saved') })
      editing = false
      onready?.(ready)
      if (ready) void loadSnaps()
    } catch (err) {
      toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(err) })
    } finally {
      busy = ''
    }
  }
  async function check(init: boolean) {
    busy = init ? 'init' : 'check'
    try {
      const r = await api.checkOffsite(init)
      toasts.push({ kind: 'info', title: r.message })
      void loadSnaps()
    } catch (err) {
      toasts.push({ kind: 'error', title: init ? 'Could not create the repository' : t('Repository not reachable'), detail: errorText(err) })
    } finally {
      busy = ''
    }
  }
  async function bringBack(s: OffsiteSnapshot) {
    try {
      const job = await api.offsiteRestore(s.id)
      track(job, { success: t('{v} is back in the backup location', { v: s.machine || s.backup }), onSuccess: onchange })
    } catch (err) {
      toasts.push({ kind: 'error', title: t('Could not bring it back'), detail: errorText(err) })
    }
  }
  const when = (t: string) => new Date(t).toLocaleString()
  let groups = $derived.by(() => {
    const m = new Map<string, OffsiteSnapshot[]>()
    for (const s of snaps ?? []) m.set(s.domainUuid, [...(m.get(s.domainUuid) ?? []), s])
    return [...m.values()]
  })
</script>

<section class="ui-panel card">
  <header class="head">
    <h2><CloudUpload size={17} /> {t('Off-site copies')}</h2>
    {#if admin && cfg && !editing}<button class="ui-btn sm" onclick={() => (editing = true)}>{configured ? 'Settings' : 'Set up'}</button>{/if}
  </header>
  {#if error}
    <div class="ui-error-box">{error}</div>
  {:else if cfg}
    {@const saved = status?.tool ?? 'restic'}
    {#if FEATURE[saved]}
      <InstallFeature feature={FEATURE[saved]!} installedHere={!!status?.version} missing={t('{tool} is not installed on this host; it copies the backups off-site.', { tool: saved })} oninstalled={load} />
    {:else if !status?.version}
      <div class="ui-error-box">{t('{tool} is not installed on this host, and this distribution does not have it.', { tool: saved })} <a href={DOCS[saved]} target="_blank" rel="noreferrer">{t('How to install it')}</a></div>
    {/if}
    {#if !editing}
      {#if configured}
        <p class="muted">
          {t('To')} <span class="mono">{cfg.repository}</span>{t('{v}{v2}. Encrypted with the repository password — without it the copies cannot be read.', { v: cfg.afterScheduled ? ' · every scheduled backup is copied' : ' · copies on request', v2: cfg.keepLast || cfg.keepDaily || cfg.keepWeekly || cfg.keepMonthly || cfg.keepYearly
            ? ` · keeps ${[cfg.keepLast && `last ${cfg.keepLast}`, cfg.keepDaily && `${cfg.keepDaily} daily`, cfg.keepWeekly && `${cfg.keepWeekly} weekly`, cfg.keepMonthly && `${cfg.keepMonthly} monthly`, cfg.keepYearly && `${cfg.keepYearly} yearly`].filter(Boolean).join(', ')} per machine`
            : ' · keeps everything' })}
          {#if cfg.immutabilityDays}{t('Nobody can delete a copy for {n} days.', { n: cfg.immutabilityDays })}{/if}
        </p>
      {:else}
        <p class="muted">{t('Not set up. A backup next to the machine does not survive a fire or a stolen server: copy backups to S3, B2, SFTP or a disk elsewhere.')}</p>
      {/if}
    {:else}
      <form class="form" onsubmit={save}>
        <label class="ui-field">
          <span class="label">{t('Copy with')}</span>
          <select class="ui-input" value={tool} onchange={(e) => pick(e.currentTarget.value as OffsiteTool)}>{#each TOOLS as x (x.id)}<option value={x.id}>{x.name}</option>{/each}</select>
          <span class="hint">{TOOLS.find((x) => x.id === tool)?.what}</span>
        </label>
        <label class="ui-field">
          <span class="label">{t('Repository')}</span>
          <input class="ui-input mono" bind:value={cfg.repository} placeholder={EXAMPLES[tool][0][1]} required />
          <span class="hint">
            {#each EXAMPLES[tool] as [l, v] (l)}<button type="button" class="ex" onclick={() => cfg && (cfg.repository = v)}>{l}</button>{/each}
          </span>
        </label>
        {#if tool === 'pbs'}
          <label class="ui-field">
            <span class="label">{t('Token secret')}</span>
            <input class="ui-input mono" type="password" bind:value={cfg.password} autocomplete="new-password" required />
            <span class="hint">{t('Of an API token with the role DatastoreBackup on the datastore; DatastorePowerUser when the retention below should apply.')}</span>
          </label>
          <div class="two">
            <label class="ui-field"><span class="label">{t('Fingerprint')} <span class="muted">{t('(optional)')}</span></span><input class="ui-input mono" bind:value={cfg.fingerprint} placeholder="64:d3:…" /></label>
            <label class="ui-field"><span class="label">{t('Namespace')} <span class="muted">{t('(optional)')}</span></span><input class="ui-input mono" bind:value={cfg.namespace} placeholder="virtomir" /></label>
          </div>
        {:else if tool !== 'rclone'}
          <label class="ui-field">
            <span class="label">{t('Repository password')}</span>
            <input class="ui-input mono" type="password" bind:value={cfg.password} autocomplete="new-password" required />
            <span class="hint">{t('Encrypts every copy. Keep it somewhere else too — without it nothing can be restored.')}</span>
          </label>
        {/if}
        {#if tool === 'borg'}<span class="hint">{t('This host’s root signs in with its SSH key; the server has to know that key and this host the server.')}</span>{/if}
        {#if tool !== 'pbs' && tool !== 'borg'}<fieldset class="env">
          <legend class="label">{t('Credentials')} <span class="muted">{t('(stay on this host)')}</span></legend>
          {#each env as row, i (i)}
            <div class="env-row">
              <input class="ui-input mono" bind:value={row.k} placeholder={t('AWS_ACCESS_KEY_ID')} />
              <input class="ui-input mono" type="password" bind:value={row.v} placeholder={row.v === OFFSITE_SECRET ? '' : 'value'} autocomplete="off" />
              <button type="button" class="ui-btn sm ghost" aria-label={t('Remove')} onclick={() => env.splice(i, 1)}><X size={13} /></button>
            </div>
          {/each}
          <button type="button" class="ui-btn sm ghost add" onclick={() => env.push({ k: '', v: '' })}><Plus size={13} /> {t('Variable')}</button>
        </fieldset>{/if}
        <label class="check"><input type="checkbox" bind:checked={cfg.afterScheduled} /> {t('Copy every scheduled backup off-site right after it is made')}</label>
        <div class="keep">
          <span class="label">{t('Keep per machine (GFS)')}</span>
          <label>{t('last')} <input class="ui-input mono" type="number" min="0" bind:value={cfg.keepLast} /></label>
          <label>{t('daily')} <input class="ui-input mono" type="number" min="0" bind:value={cfg.keepDaily} /></label>
          <label>{t('weekly')} <input class="ui-input mono" type="number" min="0" bind:value={cfg.keepWeekly} /></label>
          <label>{t('monthly')} <input class="ui-input mono" type="number" min="0" bind:value={cfg.keepMonthly} /></label>
          <label>{t('yearly')} <input class="ui-input mono" type="number" min="0" bind:value={cfg.keepYearly} /></label>
          <span class="hint">{t('All 0: keep every copy.')}</span>
        </div>
        <div class="two">
          {#if lockable}
            <label class="ui-field narrow">
              <span class="label">{t('Lock copies')} <span class="muted">{t('days, 0 = no')}</span></span>
              <input class="ui-input mono" type="number" min="0" max="3650" bind:value={cfg.immutabilityDays} placeholder="0" />
            </label>
          {/if}
          <label class="ui-field narrow">
            <span class="label">{t('Upload limit')} <span class="muted">{t('KiB/s, 0 = none')}</span></span>
            <input class="ui-input mono" type="number" min="0" bind:value={cfg.limitUploadKiB} />
          </label>
        </div>
        {#if lockable && cfg.immutabilityDays}
          <span class="hint">{t('Nobody can delete or change a locked copy before its time, also not with the keys on this host. The bucket needs Object Lock, which is chosen when it is created.')}</span>
          <label class="check"><input type="checkbox" bind:checked={cfg.governance} /> {t('People with a special permission may lift the lock (governance mode)')}</label>
        {/if}
        {#if tool === 'restic' || tool === 'borg'}
          <label class="check"><input type="checkbox" bind:checked={cfg.appendOnly} /> {t('The repository is append-only: this host cannot delete copies, so the retention is applied on the server')}</label>
        {/if}
        <div class="actions">
          <button class="ui-btn primary" disabled={!!busy}>{busy === 'save' ? 'Saving…' : 'Save'}</button>
          <button type="button" class="ui-btn ghost" onclick={() => { editing = false; void load() }}>{t('Cancel')}</button>
        </div>
      </form>
    {/if}
    {#if ready && admin && !editing}
      <div class="actions">
        <button class="ui-btn sm" disabled={!!busy} onclick={() => check(false)}>{busy === 'check' ? 'Testing…' : t('Test connection')}</button>
        <button class="ui-btn sm ghost" disabled={!!busy} onclick={() => check(true)}>{busy === 'init' ? 'Creating…' : t('Create repository')}</button>
        {#if status?.key}<a class="ui-btn sm" href={api.offsiteKeyURL()} download>{t('Download the encryption key')}</a>{/if}
      </div>
    {/if}
    {#if snapErr}
      <div class="ui-error-box">{snapErr}</div>
    {:else if snaps && snaps.length === 0}
      <p class="muted">{t('No copies yet. Use "Copy off-site" on a backup below{v}.', { v: cfg.afterScheduled ? ', or wait for the next scheduled backup' : '' })}</p>
    {:else if snaps}
      {#each groups as g (g[0].domainUuid)}
        <div class="grp">
          <div class="g-head"><b>{g[0].machine || g[0].domainUuid}</b> <span class="muted">{g.length} {g.length === 1 ? 'copy' : 'copies'}</span></div>
          {#each g as s (s.id)}
            <div class="snap">
              <span class="mono">{s.shortId}</span>
              <span>{when(s.time)}</span>
              <span class="muted">{s.sizeBytes ? formatBytes(s.sizeBytes) : ''}{s.host ? ` · from ${s.host}` : ''}{#if s.lockedUntil} · {t('locked until {when}', { when: new Date(s.lockedUntil).toLocaleDateString() })}{/if}{#if s.verified === 'failed'} · <span class="bad">{t('the server found it damaged')}</span>{:else if s.verified === 'ok'} · {t('verified')}{/if}</span>
              {#if localIds.has(s.backup)}
                <span class="muted small">{t('also here')}</span>
              {:else}
                <button class="ui-btn sm" disabled={!admin} title={session.why('admin') || t('Download it into the backup location; then restore it as a machine')} onclick={() => bringBack(s)}>
                  <CloudDownload size={13} /> {t('Bring back')}
                </button>
              {/if}
            </div>
          {/each}
        </div>
      {/each}
    {/if}
  {/if}
</section>

<style>
  .card { padding: 14px 16px; margin-bottom: 14px; }
  .head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px; }
  h2 { display: flex; gap: 8px; align-items: center; margin: 0; font-size: 15px; }
  .muted { color: var(--text-3); font-size: 12.5px; }
  .small { font-size: 12px; }
  .form { display: flex; flex-direction: column; gap: 12px; max-width: 640px; margin: 8px 0; }
  .ex { background: none; border: 0; padding: 0 8px 0 0; color: var(--accent); cursor: pointer; font: inherit; font-size: 12px; text-decoration: underline; }
  .env { border: 0; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 6px; }
  .env-row { display: grid; grid-template-columns: 1fr 1fr auto; gap: 6px; }
  .add { align-self: flex-start; }
  .check { display: flex; gap: 8px; align-items: center; font-size: 13px; }
  .keep { display: flex; flex-wrap: wrap; gap: 10px; align-items: center; font-size: 13px; }
  .keep input { width: 64px; }
  .two { display: flex; flex-wrap: wrap; gap: 12px; }
  .bad { color: var(--danger); }
  .narrow { max-width: 220px; }
  .actions { display: flex; gap: 8px; margin: 8px 0; }
  .grp { margin-top: 10px; }
  .g-head { font-size: 13px; margin-bottom: 4px; }
  .snap { display: grid; grid-template-columns: 80px 1fr 1fr auto; gap: 10px; align-items: center; font-size: 12.5px; padding: 4px 0; border-top: 1px solid var(--border); }
  @media (max-width: 560px) {
    .snap { grid-template-columns: 1fr auto; }
    .env-row { grid-template-columns: 1fr; }
  }
</style>
