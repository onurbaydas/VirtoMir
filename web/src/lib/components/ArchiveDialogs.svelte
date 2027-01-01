<script lang="ts" module>
  export type ArchiveDialog = 'export' | 'copy' | 'cloud' | null
</script>

<script lang="ts">
  // A machine leaves this host: as one file, straight to another VirtoMir installation, or to
  // a public cloud.
  import { untrack } from 'svelte'
  import { errorText } from '../api'
  import { archiveProblem, archives, ARCHIVE_EXT, freeName, matchNetwork, SECRET, type ArchiveOptions, type ArchiveTargets, type Remote } from '../archives'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { imports } from '../imports'
  import { track } from '../jobs'
  import ArchiveOptionsForm from './ArchiveOptions.svelte'
  import CloudAccounts from './CloudAccounts.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  interface Props {
    which: ArchiveDialog
    uuid: string
    name: string
    active: boolean
    /** The installation or cloud account chosen already. */
    place?: string
    onclose: () => void
  }
  let { which, uuid, name, active, place = '', onclose }: Props = $props()

  let error = $state('')
  let busy = $state(false)
  async function run(fn: () => Promise<void>) {
    busy = true
    error = ''
    try {
      await fn()
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
  $effect(() => {
    const w = which
    untrack(() => {
      error = ''
      if (w === 'export') void run(openExport)
      if (w === 'copy') {
        if (place) remote = place
        void run(openCopy)
      }
      if (w === 'cloud' && place) account = place
    })
  })

  // ---- Export ----------------------------------------------------------------------------
  let here = $state<ArchiveTargets | null>(null)
  let target = $state('')
  async function openExport() {
    here = null
    target = ''
    here = await archives.targets()
  }
  async function doExport() {
    if (!target) {
      const a = document.createElement('a')
      a.href = archives.downloadURL(uuid)
      a.download = name + ARCHIVE_EXT
      a.click()
    } else track(await archives.exportTo(uuid, target), { success: t('{name} exported to pool {pool}', { name, pool: target }) })
    onclose()
  }

  // ---- Copy ------------------------------------------------------------------------------
  let remotes = $state<Remote[] | null>(null)
  let remote = $state('')
  let there = $state<ArchiveTargets | null>(null)
  let networks = $state<string[]>([])
  let options = $state<ArchiveOptions>({ name: '', pool: '', networks: {}, keepIdentity: false })
  let adding = $state(false)
  let draft = $state<Remote>({ name: '', url: '', token: '' })
  let fingerprint = $state('')

  async function openCopy() {
    remotes = null
    there = null
    remotes = await archives.remotes()
    if (remotes.length) await choose(remotes.some((r) => r.name === remote) ? remote : remotes[0].name)
    else add()
  }
  function add(r: Remote = { name: '', url: '', token: '' }) {
    adding = true
    draft = { ...r }
    fingerprint = ''
    error = ''
  }
  async function choose(n: string) {
    adding = false
    remote = n
    there = null
    const r = await archives.remoteTargets(n, uuid)
    if (remote !== n) return
    options = {
      name: freeName(name, r.targets.machines),
      pool: (r.targets.pools.find((p) => p.name === 'default') ?? r.targets.pools[0])?.name ?? '',
      networks: Object.fromEntries(r.networks.map((x) => [x, matchNetwork(x, r.targets.networks)])),
      keepIdentity: false,
    }
    networks = r.networks
    there = r.targets
  }
  let draftProblem = $derived(!draft.name.trim() || !draft.url.trim() || !draft.token.trim() ? t('Fill in the name, the address and the token.') : '')
  async function save(fp = draft.fingerprint) {
    const r = await archives.saveRemote({ ...draft, fingerprint: fp })
    if ('fingerprint' in r) {
      fingerprint = r.fingerprint
      return
    }
    remotes = r.remotes
    await choose(draft.name.trim())
  }
  async function forget() {
    await archives.removeRemote(remote)
    remotes = (remotes ?? []).filter((r) => r.name !== remote)
    there = null
    if (remotes.length) await choose(remotes[0].name)
    else add()
  }
  let problem = $derived(there ? archiveProblem(options, there, 0, t) : '')
  async function doCopy() {
    track(await archives.copyTo(uuid, remote, $state.snapshot(options)), { success: t('{name} is on {place}', { name: options.name, place: remote }) })
    onclose()
  }

  // ---- To a cloud ------------------------------------------------------------------------
  let account = $state('')
  async function doCloud() {
    track(await imports.copyToCloud(uuid, account), { success: t('{name} is on {place}', { name, place: account }) })
    onclose()
  }
</script>

<Dialog open={which === 'export'} title={t('Export {name}', { name })} subtitle={t('Disks, firmware settings, TPM and definition in one file')} {onclose}>
  <form id="archive-export" class="form" onsubmit={(e) => (e.preventDefault(), void run(doExport))}>
    <label class="ui-field"><span class="label">{t('Where to')}</span>
      <select class="ui-input" bind:value={target}>
        <option value="">{t('Download to this computer')}</option>
        {#each (here?.pools ?? []).filter((p) => p.files) as p (p.name)}<option value={p.name}>{t('Storage pool {name}', { name: p.name })} · {t('{size} free', { size: formatBytes(p.availableBytes) })}</option>{/each}
      </select></label>
    <ul class="facts">
      <li>{active ? t('It keeps running: the disks are copied as they are at this moment, and the copy starts as after a power cut.') : t('The machine stays as it is; it cannot be started until the file is written.')}</li>
      <li>{t('Empty space takes no room, and the rest is compressed.')}</li>
      <li>{t('Import it with Machines → Import, here or on another VirtoMir. The file is not encrypted.')}</li>
    </ul>
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </form>
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="archive-export" disabled={busy}>{t('Export')}</button>
  {/snippet}
</Dialog>

<Dialog open={which === 'copy'} title={t('Copy {name} to another VirtoMir', { name })} subtitle={t('The machine here stays as it is')} width={560} {onclose}>
  {#if adding}
    <form id="archive-remote" class="form" onsubmit={(e) => (e.preventDefault(), void run(() => save()))}>
      <p class="lead">{t('An installation outside this cluster: a lab, another site, a customer.')}</p>
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={draft.name} placeholder={t('Lab')} /></label>
      <label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input mono" bind:value={draft.url} oninput={() => (fingerprint = '')} placeholder="https://virtomir.example.com:8420" autocapitalize="off" spellcheck="false" /></label>
      <label class="ui-field"><span class="label">{t('API token')}</span><input class="ui-input mono" type="password" bind:value={draft.token} onfocus={() => draft.token === SECRET && (draft.token = '')} autocomplete="off" />
        <span class="hint">{t('Make one there under Account → API tokens, with the role admin. It is kept on this host only.')}</span></label>
      {#if fingerprint}
        <div class="trust">
          <p>{t('No authority this host trusts signed the certificate. Compare its SHA-256 fingerprint with the one the other VirtoMir shows under Account → API tokens:')}</p>
          <code>{fingerprint}</code>
          <button type="button" class="ui-btn" disabled={busy} onclick={() => run(() => save(fingerprint))}>{t('It is the same: connect')}</button>
        </div>
      {/if}
      {#if error}<div class="ui-error-box">{error}</div>{/if}
    </form>
  {:else}
    <form id="archive-copy" class="form" onsubmit={(e) => (e.preventDefault(), void run(doCopy))}>
      <div class="pick">
        <label class="ui-field"><span class="label">{t('To')}</span>
          <select class="ui-input" value={remote} onchange={(e) => { const n = e.currentTarget.value; void run(() => choose(n)) }}>
            {#each remotes ?? [] as r (r.name)}<option value={r.name}>{r.name} · {r.url.replace('https://', '')}</option>{/each}
          </select></label>
        <button type="button" class="ui-btn" disabled={busy} onclick={() => add(remotes?.find((r) => r.name === remote))}>{t('Edit')}</button>
        <button type="button" class="ui-btn" disabled={busy} onclick={() => add()}>{t('Add another')}</button>
        {#if remote}<ConfirmButton label={t('Forget')} confirm={t('Forget {name}?', { name: remote })} size="md" run={() => run(forget)} />{/if}
      </div>
      {#if there}
        <ArchiveOptionsForm bind:options where={there} {networks} need={0} />
        <ul class="facts">
          <li>{active ? t('It keeps running: the disks are copied as they are at this moment, and the copy starts as after a power cut.') : t('It is sent directly; no file is written in between.')}</li>
          <li>{t('The copy stays off until you start it there.')}</li>
        </ul>
        {#if problem}<p class="hint">{problem}</p>{/if}
      {:else if busy}<p class="hint">{t('Asking {name}…', { name: remote || 'VirtoMir' })}</p>{/if}
      {#if error}<div class="ui-error-box">{error}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}
    {#if adding}
      <button class="ui-btn ghost" onclick={() => (remotes?.length ? run(() => choose(remote || remotes![0].name)) : onclose())}>{t('Cancel')}</button>
      <button class="ui-btn primary" form="archive-remote" disabled={busy || !!draftProblem} title={draftProblem}>{t('Connect')}</button>
    {:else}
      <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
      <button class="ui-btn primary" form="archive-copy" disabled={busy || !there || !!problem} title={problem}>{t('Copy')}</button>
    {/if}
  {/snippet}
</Dialog>

<Dialog open={which === 'cloud'} title={t('Copy {name} to a cloud', { name })} subtitle={t('As an image, from which you start an instance there')} width={560} {onclose}>
  <div class="form">
    {#if which === 'cloud'}<CloudAccounts bind:account />{/if}
    <ul class="facts">
      <li>{active ? t('It keeps running: the disks are copied as they are at this moment, and the copy starts as after a power cut.') : t('The machine stays as it is; it cannot be started until the copy is made.')}</li>
      <li>{t('The cloud’s network and disk drivers have to be in the machine already: current Linux distributions have them, Windows needs those of the cloud first.')}</li>
      <li>{t('The cloud charges for the image and for what passes through on the way.')}</li>
    </ul>
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </div>
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" disabled={busy || !account} title={account ? '' : t('Choose an account, or add one.')} onclick={() => run(doCloud)}>{t('Copy')}</button>
  {/snippet}
</Dialog>

<style>
  .form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .pick {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    gap: 8px;
  }
  .pick .ui-field {
    flex: 1;
    min-width: 180px;
  }
  .lead,
  .hint {
    margin: 0;
    font-size: 12.5px;
    color: var(--text-3);
  }
  .facts {
    margin: 0;
    padding-left: 18px;
    display: grid;
    gap: 4px;
    font-size: 12.5px;
    color: var(--text-3);
  }
  .trust {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 8px;
    padding: 10px 12px;
    border: 1px solid var(--border-strong);
    font-size: 13px;
  }
  .trust p {
    margin: 0;
  }
  .trust code {
    overflow-wrap: anywhere;
  }
</style>
