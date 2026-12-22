<script lang="ts">
  // The machines' names, served to the network's own DNS (#62).
  import { errorText } from '../api'
  import { plural } from '../format'
  import { t } from '../i18n.svelte'
  import { netx, type DnsZone, type DnsZoneConfig } from '../netextras'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'

  let z = $state<DnsZone | null>(null)
  let c = $state<DnsZoneConfig>({ enabled: false, zone: '', listen: [], transfer: [], networks: [], ttl: 60 })
  let transfer = $state('')
  let names = $state<{ name: string; addresses: string[] }[]>([])
  let error = $state('')
  let busy = $state(false)
  let admin = $derived(session.can('admin'))
  async function load() {
    try {
      z = await netx.zone()
      c = { ...z.config }
      if (!c.listen.length && z.addresses.length) c.listen = [z.addresses[0]]
      transfer = c.transfer.join(', ')
      names = z.config.enabled ? await netx.names() : []
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => void load())
  let problem = $derived(!c.enabled ? '' : !/^([a-z0-9_]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]*[a-z0-9])?$/i.test(c.zone.trim().replace(/\.$/, '')) ? t('Name the zone, for example vms.example.com.') : !c.listen.length ? t('Choose at least one address.') : '')
  async function save() {
    busy = true
    try {
      await netx.saveZone({ ...$state.snapshot(c), transfer: transfer.split(/[\s,]+/).filter(Boolean) })
      await load()
      toasts.push({ kind: z?.status.errors.length ? 'warn' : 'info', title: c.enabled ? t('DNS server on') : t('DNS server off'), detail: z?.status.errors.join(' · ') || undefined })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(e) })
    } finally {
      busy = false
    }
  }
  const pick = (a: string) => (c.listen = c.listen.includes(a) ? c.listen.filter((x) => x !== a) : [...c.listen, a])
</script>

{#if error}
  <div class="ui-error-box">{error}</div>
{:else if z}
  <div class="form">
    <p class="muted">{t('VirtoMir answers for the machines\' names (web1.vms.example.com) and their addresses, of every host of the cluster.')}</p>
    <label class="ui-switch"><input type="checkbox" bind:checked={c.enabled} disabled={!admin} /> {t('Answer DNS questions on this host')}</label>
    {#if c.enabled}
      <div class="two">
        <label class="ui-field"><span class="label">{t('Zone')}</span><input class="ui-input mono" bind:value={c.zone} placeholder="vms.example.com" disabled={!admin} /></label>
        <label class="ui-field"><span class="label">{t('Servers that may copy the zone (AXFR)')}</span><input class="ui-input mono" bind:value={transfer} placeholder="192.168.1.53" disabled={!admin} /></label>
      </div>
      <div class="ui-field"><span class="label">{t('Answer on')}</span>
        <div class="addrs">{#each [...new Set([...z.addresses, ...c.listen])] as a (a)}<label class="ui-switch"><input type="checkbox" checked={c.listen.includes(a)} disabled={!admin} onchange={() => pick(a)} /> <span class="mono">{a}</span></label>{/each}</div></div>
      {#if !problem}
        <div class="ui-field"><span class="label">{t('In the DNS server of your network, either delegate the zone')}</span>
          <pre class="mono">{c.zone}. NS ns.{c.zone}.
{c.listen.map((a) => `ns.${c.zone}. ${a.includes(':') ? 'AAAA' : 'A'} ${a}`).join('\n')}</pre>
          <span class="hint">{t('… or forward questions for the zone to {address}.', { address: c.listen[0] })}</span></div>
      {/if}
    {/if}
    <div class="bar">
      <button class="ui-btn primary" disabled={!admin || busy || !!problem} title={session.why('admin')} onclick={() => void save()}>{busy ? t('Saving…') : t('Save')}</button>
      <span class="muted">{problem || (z.status.running.length ? t('Answers on {list}: {names}, {questions} questions so far.', { list: z.status.running.join(', '), names: plural(z.status.names, 'name'), questions: z.status.questions }) : '')}</span>
    </div>
    {#each z.status.errors as e (e)}<div class="ui-error-box">{e}</div>{/each}
    {#if names.length}
      <details><summary>{t('Names')}</summary>
        <div class="names">{#each names as n (n.name + n.addresses[0])}<span class="mono">{n.name}</span><span class="mono muted">{n.addresses.join(', ')}</span>{/each}</div></details>
    {/if}
  </div>
{/if}

<style>
  .form { display: flex; flex-direction: column; gap: 12px; }
  .two { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 12px; }
  .addrs { display: flex; flex-wrap: wrap; gap: 8px 16px; }
  .muted { margin: 0; color: var(--text-3); font-size: 13px; }
  .hint { color: var(--text-3); font-size: 12.5px; }
  .bar { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
  .names { display: grid; grid-template-columns: max-content 1fr; gap: 4px 16px; font-size: 12.5px; margin-top: 8px; }
  pre { margin: 0; padding: 10px 12px; background: var(--surface-2); border-radius: var(--r-md); font-size: 12px; overflow-x: auto; }
</style>
