<script lang="ts">
  // Encryption of a machine's disks: on or off per disk while the machine is off, where the key
  // is kept, and the image from before, which stays until the machine has run from the new one.
  import '../deck.css'
  import Lock from '@lucide/svelte/icons/lock'
  import LockOpen from '@lucide/svelte/icons/lock-open'
  import { errorText } from '../api'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import { diskKeys, type DiskCrypt } from '../storagepolicy'
  import ConfirmButton from './ConfirmButton.svelte'

  let { uuid, running = false, onchange }: { uuid: string; running?: boolean; onchange?: () => void } = $props()

  let disks = $state<DiskCrypt[] | null>(null)
  let services = $state<{ id: string; name: string }[]>([])
  let service = $state('builtin')
  let error = $state('')
  let admin = $derived(session.can('admin'))

  async function load() {
    try {
      const r = await diskKeys.machine(uuid)
      disks = r.disks
      services = r.services
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void running
    void load()
  })
  const changed = () => {
    void load()
    onchange?.()
  }

  async function crypt(d: DiskCrypt, encrypt: boolean) {
    const job = await diskKeys.crypt(uuid, d.target, encrypt, service)
    track(job, { success: encrypt ? t('{disk} is encrypted', { disk: d.target }) : t('{disk} is no longer encrypted', { disk: d.target }), onSuccess: changed })
  }
  async function act(fn: () => Promise<unknown>, title: string) {
    await fn()
    toasts.push({ kind: 'info', title })
    changed()
  }
</script>

{#if error || disks?.length}<section class="deck">
  <div class="card ui-panel">
    <div class="card-head">
      <h3>{t('Disk encryption')}</h3>
      <span class="pill warn">{t('experimental')}</span>
    </div>
    <p class="muted small">{t('An encrypted disk is opened by this host with a key it fetches when the machine starts. Without the key nobody reads the disk, a copy of it or a backup.')}</p>
    {#if error}<div class="ui-error-box">{error}</div>{/if}
    {#each disks ?? [] as d (d.target)}
      <div class="disk">
        <div class="what">
          {#if d.keyId}<Lock size={15} />{:else}<LockOpen size={15} />{/if}
          <strong class="mono">{d.target}</strong>
          <span class="muted">{formatBytes(d.capacityBytes)} · {d.pool || '–'}</span>
          {#if d.key}
            <span class="muted">{t('Key: {service}', { service: d.key.serviceName })}</span>
            {#if d.key.state !== 'active'}<span class="pill drop">{d.key.state === 'locked' ? t('key locked') : t('key destroyed')}</span>{/if}
            {#if d.key.unfinished}<span class="pill drop">{t('key change interrupted')}</span>{/if}
            {#if !d.key.exported}<span class="pill warn">{t('key not in a recovery file')}</span>{/if}
          {:else if d.keyId}
            <span class="muted">{t('encrypted outside VirtoMir')}</span>
          {:else}
            <span class="muted">{t('not encrypted')}</span>
          {/if}
        </div>
        {#if admin && !d.old && (d.key || !d.keyId)}
          <div class="acts">
            {#if !d.keyId && services.length > 1}
              <label class="ui-field"><span>{t('Keep the key in')}</span>
                <select class="ui-input" bind:value={service}>{#each services as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select>
              </label>
            {/if}
            {#if d.keyId}
              <ConfirmButton label={t('Decrypt…')} confirm={t('Write a readable copy')} disabled={running} run={() => crypt(d, false)} failure={t('Could not do it')} />
            {:else}
              <ConfirmButton label={t('Encrypt…')} confirm={t('Write an encrypted copy')} disabled={running} run={() => crypt(d, true)} failure={t('Could not do it')} />
            {/if}
            {#if running}<span class="muted small">{t('Shut the machine down first: its disk is rewritten.')}</span>{/if}
          </div>
        {/if}
        {#if d.old}
          <div class="old">
            <p class="small">{t('The image from before is kept: {path}', { path: d.old.path })}{#if !d.old.keyId} {t('It is not encrypted.')}{/if}</p>
            {#if admin}
              <div class="acts">
                <ConfirmButton label={t('Delete it')} confirm={t('Delete for good')} disabled={!d.old.started} run={() => act(() => diskKeys.dropImage(uuid, d.target), t('The earlier image is deleted'))} failure={t('Could not do it')} />
                <ConfirmButton label={t('Go back to it')} confirm={t('Lose what was written since')} disabled={running} run={() => act(() => diskKeys.undo(uuid, d.target), t('The machine uses the earlier image again'))} failure={t('Could not do it')} />
                {#if !d.old.started}<span class="muted small">{t('It can be deleted once the machine has run from the new image.')}</span>
                {:else if running}<span class="muted small">{t('To go back, shut the machine down first.')}</span>{/if}
              </div>
            {/if}
          </div>
        {/if}
      </div>
    {/each}
    {#if disks && disks.some((d) => d.keyId)}
      <p class="muted small">{t('Suspending to disk writes the memory of the machine to this host unencrypted.')}</p>
    {/if}
  </div>
</section>{/if}

<style>
  .disk {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 10px 0;
    border-top: 1px solid var(--border);
  }
  .what,
  .acts {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
  }
  .old {
    padding: 10px 12px;
    border-left: 3px solid var(--warn);
    background: var(--surface-2);
    border-radius: var(--radius-sm);
  }
  .old p {
    margin: 0 0 8px;
    overflow-wrap: anywhere;
  }
</style>
