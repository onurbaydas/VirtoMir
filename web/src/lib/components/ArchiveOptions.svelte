<script lang="ts">
  // What a machine that comes from an archive or goes to another installation becomes there:
  // its name, pool and networks, prefilled so that nothing has to be typed.
  import { t } from '../i18n.svelte'
  import { formatBytes } from '../format'
  import type { ArchiveOptions, ArchiveTargets } from '../archives'

  interface Props {
    options: ArchiveOptions
    where: ArchiveTargets
    /** The machine's networks, as network:<name> or bridge:<name>. */
    networks: string[]
    need: number
  }
  let { options = $bindable(), where, networks, need }: Props = $props()
  const placeName = (p: string) => (p.startsWith('bridge:') ? t('Bridge {name}', { name: p.slice(7) }) : p.slice(p.indexOf(':') + 1))
</script>

<div class="row2">
  <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={options.name} spellcheck="false" autocapitalize="off" /></label>
  <label class="ui-field"><span class="label">{t('Disks go to')}</span>
    <select class="ui-input" bind:value={options.pool}>
      {#each where.pools as p (p.name)}<option value={p.name}>{p.name} · {t('{size} free', { size: formatBytes(p.availableBytes) })}</option>{/each}
    </select></label>
</div>
{#if need}<span class="hint">{t('Its disks hold {size}.', { size: formatBytes(need) })}</span>{/if}
{#each networks as n (n)}
  <label class="ui-field"><span class="label">{t('Network {name} becomes', { name: placeName(n) })}</span>
    <select class="ui-input" bind:value={options.networks[n]}>
      {#each where.networks as p (p)}<option value={p}>{placeName(p)}</option>{/each}
      <option value="none">{t('no adapter')}</option>
    </select></label>
{/each}
<label class="check"><input type="checkbox" bind:checked={options.keepIdentity} />
  <span>{t('Keep its UUID and MAC addresses')}<span class="hint">{t('Only when the original will not run any more: two machines with the same addresses disturb each other.')}</span></span></label>

<style>
  .row2 {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 10px;
  }
  .hint {
    display: block;
    color: var(--text-3);
    font-size: 12.5px;
  }
  .check {
    display: flex;
    align-items: flex-start;
    gap: 8px;
    font-size: 13px;
  }
</style>
