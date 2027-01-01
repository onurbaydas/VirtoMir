<script lang="ts">
  // The keys of encrypted disks, the services they are kept in, and the recovery file.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { toasts } from '../toast.svelte'
  import { machineHref } from '../router.svelte'
  import { diskKeys, serviceProblem, type BackupKeys, type DiskKey, type KeyService } from '../storagepolicy'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  let keys = $state<DiskKey[] | null>(null)
  let services = $state<KeyService[]>([])
  let backups = $state<BackupKeys[]>([])
  let error = $state('')
  let showGone = $state(false)
  let shown = $derived((keys ?? []).filter((k) => showGone || k.state !== 'destroyed'))
  let unsaved = $derived((keys ?? []).filter((k) => k.state !== 'destroyed' && !k.exported))
  let unreadable = $derived(backups.filter((b) => b.missing))

  async function load() {
    try {
      ;({ keys, services } = await diskKeys.all())
      error = ''
    } catch (e) {
      error = errorText(e)
    }
    diskKeys.backups().then((b) => (backups = b)).catch(() => {})
  }
  $effect(() => void load())

  async function act(fn: () => Promise<unknown>, title: string) {
    await fn()
    toasts.push({ kind: 'info', title })
    void load()
  }
  const KINDS = { builtin: 'This host', transit: 'Vault or OpenBao, transit', kv: 'Vault or OpenBao, key/value', kmip: 'KMIP key server' }

  // ---- Key service -------------------------------------------------------------------------
  let form = $state<Partial<KeyService> | null>(null)
  let busy = $state(false)
  let formError = $state('')
  let missing = $derived(form ? serviceProblem(form) : '')
  async function saveService() {
    if (!form) return
    busy = true
    formError = ''
    try {
      await diskKeys.saveService(form)
      form = null
      toasts.push({ kind: 'info', title: t('The key service answered and is saved') })
      void load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }

  // ---- Recovery file -----------------------------------------------------------------------
  let recovery = $state<'' | 'export' | 'import'>('')
  let password = $state('')
  let again = $state('')
  let file = $state<File | null>(null)
  let into = $state('builtin')
  let recoveryMissing = $derived.by(() => {
    if (recovery === 'import' && !file) return t('Choose the recovery file.')
    if (password.length < 12) return t('The password has at least 12 characters.')
    if (recovery === 'export' && password !== again) return t('Type the same password twice.')
    return ''
  })
  function openRecovery(what: 'export' | 'import') {
    recovery = what
    password = again = formError = ''
    file = null
  }
  async function runRecovery() {
    busy = true
    formError = ''
    try {
      if (recovery === 'export') {
        const r = await diskKeys.exportFile(password)
        const a = document.createElement('a')
        a.href = URL.createObjectURL(new Blob([JSON.stringify(r, null, 2)], { type: 'application/json' }))
        a.download = `disk-keys-${new Date().toISOString().slice(0, 10)}.json`
        a.click()
        setTimeout(() => URL.revokeObjectURL(a.href), 10_000)
        toasts.push({ kind: 'info', title: t('Keep the file and its password apart from the backups') })
      } else {
        let doc: unknown
        try {
          doc = JSON.parse(await file!.text())
        } catch {
          throw new Error(t('This is not a recovery file.'))
        }
        const n = await diskKeys.importFile(doc, password, into)
        toasts.push({ kind: 'info', title: t('{n} keys taken from the file', { n }) })
      }
      recovery = ''
      password = again = ''
      void load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }

  // ---- Destroy -----------------------------------------------------------------------------
  let doomed = $state<DiskKey | null>(null)
  let typed = $state('')
  async function destroy() {
    if (!doomed) return
    busy = true
    formError = ''
    try {
      await diskKeys.destroy(doomed.id, typed)
      doomed = null
      toasts.push({ kind: 'info', title: t('The key is destroyed') })
      void load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if unreadable.length}
  <div class="ui-error-box">{t('{n} backups cannot be restored: their key is destroyed or not known here. If you have a recovery file, import it.', { n: unreadable.length })} {unreadable.slice(0, 5).map((b) => b.domain).join(', ')}</div>
{/if}
{#if unsaved.length}
  <div class="note">{t('{n} keys are in no recovery file. If this host and its key service are lost, those disks and their backups are lost too.', { n: unsaved.length })}</div>
{/if}

<div class="bar">
  <h3>{t('Keys')}</h3>
  <div class="right">
    <button class="ui-btn sm" disabled={!(keys ?? []).some((k) => k.state !== 'destroyed')} onclick={() => openRecovery('export')}>{t('Write a recovery file')}</button>
    <button class="ui-btn sm" onclick={() => openRecovery('import')}>{t('Import a recovery file')}</button>
  </div>
</div>
{#if keys && !shown.length}
  <p class="muted">{t('No disk is encrypted yet. Open a machine that is off, then Hardware, and encrypt its disk there.')}</p>
{:else}
  <table class="t">
    <thead><tr><th>{t('Machine')}</th><th>{t('Disk')}</th><th>{t('Kept in')}</th><th>{t('Changed')}</th><th>{t('State')}</th><th></th></tr></thead>
    <tbody>
      {#each shown as k (k.id)}
        <tr class:disabled={k.state === 'destroyed'}>
          <td><a href={machineHref(k.machine)}>{k.machineName}</a></td>
          <td class="mono">{k.target}</td>
          <td>{k.serviceName}</td>
          <td>{new Date(k.changed).toLocaleDateString()}</td>
          <td>
            {#if k.unfinished}<span class="pill drop">{t('key change interrupted')}</span>
            {:else if k.state === 'active'}<span class="pill">{t('in use')}</span>
            {:else if k.state === 'locked'}<span class="pill warn">{t('key locked')}</span>
            {:else}<span class="pill off">{t('key destroyed')}</span>{/if}
          </td>
          <td class="right-cell">
            {#if k.state !== 'destroyed'}
              <ConfirmButton label={k.state === 'locked' ? t('Unlock') : t('Lock')} confirm={k.state === 'locked' ? t('Give it out again') : t('The machine will not start')} run={() => act(() => diskKeys.lock(k.id, k.state !== 'locked'), t('Done'))} />
              <ConfirmButton label={t('Change key')} confirm={t('Machine must be off')} disabled={k.state !== 'active'} failure={t('Could not do it')} run={async () => track(await diskKeys.renew(k.id), { success: t('The key is changed. Write a new recovery file.'), onSuccess: load, onFailure: load })} />
              {#if k.oldVersions}<ConfirmButton label={t('Forget old keys')} confirm={t('Older backups become unreadable')} run={() => act(() => diskKeys.dropOld(k.id), t('Done'))} />{/if}
              {#if services.length > 1}
                <select class="ui-input" aria-label={t('Kept in')} value={k.service} onchange={(e) => { const to = e.currentTarget.value; act(() => diskKeys.keepIn(k.id, to), t('Done')).catch((err) => { toasts.push({ kind: 'error', title: t('Could not do it'), detail: errorText(err) }); void load() }) }}>
                  {#each services as s (s.id)}<option value={s.id}>{s.name}</option>{/each}
                </select>
              {/if}
              <button class="ui-btn sm danger" onclick={() => { doomed = k; typed = ''; formError = '' }}>{t('Destroy…')}</button>
            {/if}
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
{/if}
{#if (keys ?? []).some((k) => k.state === 'destroyed')}
  <label class="ui-switch"><input type="checkbox" bind:checked={showGone} /> {t('Show destroyed keys')}</label>
{/if}

<div class="bar services">
  <h3>{t('Where keys are kept')}</h3>
  <div class="right"><button class="ui-btn sm" onclick={() => { form = { kind: 'transit', name: 'Vault', address: '', mount: '', keyName: '' }; formError = '' }}><Plus size={14} /> {t('Add a key service')}</button></div>
</div>
{#each services as s (s.id)}
  <div class="card ui-panel">
    <div class="card-head">
      <strong>{s.id === 'builtin' ? t('This host') : s.name}</strong>
      <span class="muted">{s.kind === 'builtin' ? t('an encrypted file in the state folder; root on this host can read it') : `${t(KINDS[s.kind])} · ${s.address}`}</span>
      {#if s.kind !== 'builtin'}
        <div class="right">
          <ConfirmButton label={t('Test')} confirm={t('Ask it now')} run={() => act(() => diskKeys.testService(s.id), t('The key service answered'))} failure={t('The key service did not answer')} />
          {#if s.kind === 'transit'}<ConfirmButton label={t('New wrapping key')} confirm={t('Wrap all keys anew')} run={() => act(() => diskKeys.rewrap(s.id), t('All keys are wrapped with the new key'))} />{/if}
          <button class="ui-btn sm" onclick={() => { form = { ...s }; formError = '' }}>{t('Edit')}</button>
          <ConfirmButton label={t('Remove')} confirm={t('Remove the key service')} run={() => act(() => diskKeys.removeService(s.id), t('Done'))} failure={t('Could not do it')} />
        </div>
      {/if}
    </div>
  </div>
{/each}

<Dialog open={!!form} title={form?.id ? t('Edit key service') : t('Add a key service')} subtitle={t('A machine starts only while its key service answers. Experimental: not tried with every product.')} width={560} onclose={() => (form = null)}>
  {#if form}
    <div class="deck-form form">
      <label class="ui-field"><span>{t('Kind')}</span>
        <select class="ui-input" bind:value={form.kind} disabled={!!form.id}>
          <option value="transit">{t('Vault or OpenBao, transit')}</option><option value="kv">{t('Vault or OpenBao, key/value')}</option><option value="kmip">{t('KMIP key server')}</option>
        </select>
      </label>
      <label class="ui-field"><span>{t('Name')}</span><input class="ui-input" bind:value={form.name} /></label>
      <label class="ui-field"><span>{t('Address')}</span><input class="ui-input" bind:value={form.address} placeholder={form.kind === 'kmip' ? 'kms.example.com:5696' : 'https://vault.example.com:8200'} /></label>
      {#if form.kind !== 'kmip'}
        <div class="row">
          <label class="ui-field"><span>{t('Mount')}</span><input class="ui-input" bind:value={form.mount} placeholder={form.kind === 'kv' ? 'secret' : 'transit'} /></label>
          {#if form.kind === 'transit'}<label class="ui-field"><span>{t('Wrapping key')}</span><input class="ui-input" bind:value={form.keyName} placeholder="virtomir" /></label>{/if}
          <label class="ui-field"><span>{t('Namespace (optional)')}</span><input class="ui-input" bind:value={form.namespace} /></label>
        </div>
        <label class="ui-field"><span>{t('Token')}</span><input class="ui-input" type="password" autocomplete="off" bind:value={form.token} placeholder={form.id ? t('unchanged') : ''} /></label>
        <div class="row">
          <label class="ui-field"><span>{t('or role ID')}</span><input class="ui-input" bind:value={form.roleId} /></label>
          <label class="ui-field"><span>{t('and secret ID')}</span><input class="ui-input" type="password" autocomplete="off" bind:value={form.secretId} /></label>
        </div>
      {/if}
      <label class="ui-field"><span>{form.kind === 'kmip' ? t('CA certificate of the server (PEM)') : t('CA certificate of the server (PEM), if it is not a public one')}</span><textarea class="ui-input mono" rows="3" bind:value={form.caCert}></textarea></label>
      {#if form.kind === 'kmip'}
        <label class="ui-field"><span>{t('Client certificate (PEM)')}</span><textarea class="ui-input mono" rows="3" bind:value={form.clientCert}></textarea></label>
        <label class="ui-field"><span>{t('Its private key (PEM)')}</span><textarea class="ui-input mono" rows="3" bind:value={form.clientKey} placeholder={form.id ? t('unchanged') : ''}></textarea></label>
      {/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </div>
  {/if}
  {#snippet footer()}
    <span class="muted">{missing}</span>
    <button class="ui-btn primary" disabled={!!missing || busy} onclick={saveService}>{busy ? t('Asking it…') : t('Test and save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!recovery} title={recovery === 'export' ? t('Write a recovery file') : t('Import a recovery file')} subtitle={recovery === 'export' ? t('All keys, encrypted with a password. Whoever has both can read every encrypted disk.') : t('Takes the keys this host does not have.')} onclose={() => (recovery = '')}>
  <div class="deck-form form">
    {#if recovery === 'import'}
      <label class="ui-field"><span>{t('Recovery file')}</span><input class="ui-input" type="file" accept=".json,application/json" onchange={(e) => (file = e.currentTarget.files?.[0] ?? null)} /></label>
      {#if services.length > 1}
        <label class="ui-field"><span>{t('Keep the keys in')}</span><select class="ui-input" bind:value={into}>{#each services as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select></label>
      {/if}
    {/if}
    <label class="ui-field"><span>{t('Password of the file')}</span><input class="ui-input" type="password" autocomplete="new-password" bind:value={password} /></label>
    {#if recovery === 'export'}<label class="ui-field"><span>{t('Again')}</span><input class="ui-input" type="password" autocomplete="new-password" bind:value={again} /></label>{/if}
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </div>
  {#snippet footer()}
    <span class="muted">{recoveryMissing}</span>
    <button class="ui-btn primary" disabled={!!recoveryMissing || busy} onclick={runRecovery}>{recovery === 'export' ? t('Write it') : t('Import')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!doomed} title={t('Destroy the key of {name} {disk}', { name: doomed?.machineName ?? '', disk: doomed?.target ?? '' })} subtitle={t('The disk and all its backups can never be read again, unless a recovery file has the key.')} onclose={() => (doomed = null)}>
  <div class="deck-form form">
    <label class="ui-field"><span>{t('Type {name} to confirm', { name: doomed?.machineName ?? '' })}</span><input class="ui-input" bind:value={typed} /></label>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </div>
  {#snippet footer()}
    <button class="ui-btn danger" disabled={typed !== doomed?.machineName || busy} onclick={destroy}>{t('Destroy the key')}</button>
  {/snippet}
</Dialog>

<style>
  .note {
    padding: 10px 12px;
    margin-bottom: 12px;
    border-left: 3px solid var(--warn);
    background: var(--surface-2);
    border-radius: var(--radius-sm);
  }
  .services {
    margin-top: 24px;
  }
  textarea {
    height: auto;
    resize: vertical;
  }
</style>
