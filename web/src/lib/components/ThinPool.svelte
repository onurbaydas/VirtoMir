<script lang="ts">
  // LVM: which thin pool new volumes come from, and how full it really is.
  import { api, errorText, type Pool, type ThinPool } from '../api'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import Dialog from './Dialog.svelte'

  let { pool, onchange }: { pool: Pool; onchange: () => void } = $props()
  let open = $state(false)
  let list = $state<ThinPool[]>([])
  let choice = $state('')
  let size = $state(100)
  let busy = $state(false)
  let error = $state('')
  const NEW = ' new'
  let freeGiB = $derived(Math.floor(pool.availableBytes / 2 ** 30))

  async function show() {
    open = true
    error = ''
    try {
      list = await api.thinPools(pool.name)
      choice = pool.thin?.name ?? list[0]?.name ?? NEW
      // Thin metadata and snapshots of the group need a little room of their own.
      size = Math.max(1, Math.floor(freeGiB * 0.9))
    } catch (e) {
      error = errorText(e)
    }
  }
  async function save() {
    busy = true
    error = ''
    try {
      const name = choice === NEW ? 'virtomir-thin' : choice
      await api.setThinPool(pool.name, { name, create: choice === NEW, sizeGiB: choice === NEW ? size : 0 })
      toasts.push({ kind: 'info', title: name ? t('New volumes of {pool} are thin now', { pool: pool.name }) : t('New volumes of {pool} take their whole size again', { pool: pool.name }) })
      open = false
      onchange()
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<p class="thin">
  {#if pool.thin}
    {t('Thin pool {name}: machines were promised {promised}, and the disks hold {used} of {size}.', { name: pool.thin.name, promised: formatBytes(pool.thin.virtualBytes), used: formatBytes(pool.allocationBytes), size: formatBytes(pool.capacityBytes) })}
    {#if pool.thin.metaPercent > 80}<strong>{t('Its metadata is {n} % full; extend it before machines get write errors.', { n: Math.round(pool.thin.metaPercent) })}</strong>{/if}
  {:else}
    {t('Volumes take their whole size at once. With a thin pool they only take what is written.')}
  {/if}
  <button class="ui-btn sm" disabled={!session.can('admin') || !pool.active} title={session.why('admin')} onclick={show}>{pool.thin ? t('Change') : t('Use a thin pool')}</button>
</p>

<Dialog bind:open title={t('Thin volumes in {name}', { name: pool.name })} subtitle={t('For new volumes; those that exist stay as they are')}>
  <form id="thin" class="form" onsubmit={(e) => (e.preventDefault(), save())}>
    <label class="ui-field"><span class="label">{t('New volumes come from')}</span>
      <select class="ui-input" bind:value={choice}>
        {#each list as p (p.name)}<option value={p.name}>{t('Thin pool {name}', { name: p.name })} · {formatBytes(p.sizeBytes)} · {t('{n} % full', { n: Math.round(p.dataPercent) })}</option>{/each}
        {#if freeGiB > 1 && !pool.thin}<option value={NEW}>{t('A new thin pool')}</option>{/if}
        <option value="">{t('The volume group itself (whole size at once)')}</option>
      </select></label>
    {#if choice === NEW}
      <label class="ui-field"><span class="label">{t('Size (GiB)')}</span><input class="ui-input" type="number" min="1" max={freeGiB} bind:value={size} />
        <span class="hint">{t('{n} GiB of the volume group are free.', { n: freeGiB })}</span></label>
    {/if}
    {#if choice}<p class="hint">{t('Machines can be promised more than there is. Watch how full it gets: the “pool free space” alert counts the real room.')}</p>{/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </form>
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (open = false)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="thin" disabled={busy}>{t('Save')}</button>
  {/snippet}
</Dialog>

<style>
  .thin {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    margin: 0 0 12px;
    color: var(--text-2);
    font-size: 13px;
  }
  .thin strong {
    color: var(--danger);
  }
  .form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .hint {
    margin: 0;
    color: var(--text-3);
    font-size: 12.5px;
  }
</style>
