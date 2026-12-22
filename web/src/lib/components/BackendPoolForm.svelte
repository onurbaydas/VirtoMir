<script lang="ts">
  // The part of the New pool dialog for btrfs, CephFS and LINSTOR.
  import type { PoolSpec } from '../api'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import type { BackendKind, StorageBackends } from '../storage'

  let { kind, name, backends, spec = $bindable() }: { kind: BackendKind; name: string; backends: StorageBackends | null; spec: Partial<PoolSpec> } = $props()

  let place = $state('')
  let fs = $state('')
  let folder = $state('/')
  let monitors = $state('')
  let user = $state('')
  let key = $state('')
  let own = $state(true) // the Ceph cluster this host manages
  let source = $state('')
  let copies = $state(2)

  let managed = $derived(!!backends?.cephfs.managed && own)
  let pools = $derived(backends?.linstor.storagePools ?? [])
  let chosen = $derived(pools.find((p) => p.name === source))
  let btrfsRoot = $derived(place || (backends?.btrfs[0] ?? '/'))

  $effect(() => {
    if (!source && pools.length) {
      source = pools[0].name
      copies = Math.min(2, pools[0].nodes.length)
    }
    if (!fs) fs = backends?.cephfs.fileSystems[0] ?? 'vms'
  })
  $effect(() => {
    if (kind === 'btrfs') spec = { path: `${btrfsRoot === '/' ? '' : btrfsRoot}/virtomir/${name || 'pool'}` }
    else if (kind === 'linstor') spec = { source, copies: Number(copies) }
    else
      spec = {
        fs: fs.trim(),
        export: folder.trim() || '/',
        ...(managed ? {} : { monitors: monitors.split(/[\s,]+/).filter(Boolean), cephUser: user.trim(), cephKey: key.trim() }),
      }
  })
</script>

{#if kind === 'btrfs'}
  {#if (backends?.btrfs.length ?? 0) > 1}
    <label class="ui-field"><span class="label">{t('File system')}</span>
      <select class="ui-input" value={btrfsRoot} onchange={(e) => (place = e.currentTarget.value)}>
        {#each backends?.btrfs ?? [] as b (b)}<option value={b}>{b}</option>{/each}
      </select></label>
  {/if}
  <span class="hint">{t('A subvolume of its own at {path}. Copying a machine is instant there and takes no space until something changes.', { path: spec.path ?? '' })}</span>
{:else if kind === 'linstor'}
  {#if backends?.linstor.error}
    <div class="ui-error-box">{backends.linstor.error}</div>
  {:else if !backends?.linstor.thisNode}
    <div class="ui-error-box">{t('This host is no node of the LINSTOR cluster yet. Add it there first (linstor node create).')}</div>
  {:else if !pools.length}
    <div class="ui-error-box">{t('LINSTOR has no storage pool yet. Make one there first (linstor storage-pool create).')}</div>
  {:else}
    <label class="ui-field"><span class="label">{t('LINSTOR storage pool')}</span>
      <select class="ui-input" bind:value={source}>
        {#each pools as p (p.name)}<option value={p.name}>{p.name} · {p.nodes.join(', ')} · {t('{free} free', { free: formatBytes(p.freeBytes) })}</option>{/each}
      </select></label>
    <label class="ui-field"><span class="label">{t('Copies of the data')}</span>
      <input class="ui-input" type="number" min="1" max={chosen?.nodes.length ?? 1} bind:value={copies} />
      <span class="hint">{copies > 1 ? t('Each disk is written to {n} hosts at once. When one fails, its machines restart on another with the same data.', { n: copies }) : t('One copy only: when its host fails, the data is gone.')}</span></label>
  {/if}
{:else}
  {#if backends?.cephfs.managed}
    <label class="ui-switch"><input type="checkbox" bind:checked={own} /> {t('On the Ceph cluster of this host')}</label>
  {/if}
  <div class="row2">
    <label class="ui-field"><span class="label">{t('File system')}</span>
      <input class="ui-input mono" bind:value={fs} list="cephfs-names" required pattern="[A-Za-z0-9][A-Za-z0-9._\-]*" />
      <datalist id="cephfs-names">{#each backends?.cephfs.fileSystems ?? [] as f (f)}<option value={f}></option>{/each}</datalist></label>
    <label class="ui-field"><span class="label">{t('Folder')}</span><input class="ui-input mono" bind:value={folder} pattern="/.*" /></label>
  </div>
  {#if managed}
    <span class="hint">{t('Made if it does not exist, with a user and key of its own.')}</span>
  {:else}
    <label class="ui-field"><span class="label">{t('Monitors')}</span><input class="ui-input mono" bind:value={monitors} placeholder="10.0.0.1, 10.0.0.2" required /></label>
    <div class="row2">
      <label class="ui-field"><span class="label">{t('User')}</span><input class="ui-input mono" bind:value={user} required /></label>
      <label class="ui-field"><span class="label">{t('Key')}</span><input class="ui-input mono" type="password" bind:value={key} autocomplete="off" required /></label>
    </div>
  {/if}
{/if}

<style>
  .row2 {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
  }
</style>
