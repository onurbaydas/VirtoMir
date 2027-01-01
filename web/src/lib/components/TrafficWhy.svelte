<script lang="ts">
  // "Why does this not get through?": one sentence, what to do, and every step that was looked at.
  import { traffic, type Answer, type Overview } from '../flows'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'

  let { o }: { o: Overview } = $props()
  let from = $state('outside')
  let fromAddress = $state('')
  let to = $state('')
  let toAddress = $state('')
  let protocol = $state('tcp')
  let port = $state<number | null>(443)
  let a = $state<Answer | null>(null)
  let error = $state('')
  let busy = $state(false)
  let machines = $derived([...o.machines].sort((x, y) => x.name.localeCompare(y.name)))
  $effect(() => {
    if (!to && machines.length) to = machines[0].id
  })
  const IP = /^[0-9a-fA-F.:]{3,45}$/
  let src = $derived(from === 'address' ? fromAddress.trim() : from)
  let dst = $derived(to === 'address' ? toAddress.trim() : to)
  let problem = $derived(
    (from === 'address' && !IP.test(src)) || (to === 'address' && !IP.test(dst)) ? t('Enter an IP address.') : !dst ? t('Choose where it should go.') : src === dst ? t('Choose two different ends.')
      : protocol !== 'icmp' && !(port && port >= 1 && port <= 65535 && Number.isInteger(port)) ? t('The port is 1 to 65535.') : '',
  )
  async function ask() {
    if (problem) return
    busy = true
    a = null
    try {
      a = await traffic.explain({ from: src, to: dst, protocol, port: protocol === 'icmp' ? 0 : (port ?? 0) })
      error = ''
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<section class="ui-panel card">
  <form onsubmit={(e) => (e.preventDefault(), void ask())}>
    <label class="ui-field"><span class="label">{t('From')}</span>
      <select class="ui-input" bind:value={from}><option value="outside">{t('Outside')}</option><option value="host">{t('This host')}</option><option value="address">{t('an address')}</option>{#each machines as m (m.id)}<option value={m.id}>{m.name}</option>{/each}</select></label>
    {#if from === 'address'}<label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input" bind:value={fromAddress} placeholder="192.168.1.20" /></label>{/if}
    <label class="ui-field"><span class="label">{t('To')}</span>
      <select class="ui-input" bind:value={to}>{#each machines as m (m.id)}<option value={m.id}>{m.name}</option>{/each}<option value="host">{t('This host')}</option><option value="address">{t('an address')}</option></select></label>
    {#if to === 'address'}<label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input" bind:value={toAddress} placeholder="9.9.9.9" /></label>{/if}
    <label class="ui-field"><span class="label">{t('Protocol')}</span><select class="ui-input" bind:value={protocol}><option value="tcp">tcp</option><option value="udp">udp</option><option value="icmp">{t('ping')}</option></select></label>
    {#if protocol !== 'icmp'}<label class="ui-field port"><span class="label">{t('Port')}</span><input class="ui-input" type="number" min="1" max="65535" bind:value={port} /></label>{/if}
    <button class="ui-btn primary" disabled={busy || !!problem} title={problem}>{busy ? t('Looking…') : t('Why not?')}</button>
  </form>
  <p class="muted small">{problem || t('Nothing is sent and nothing is changed: rules, networks and firewalls are only read.')}</p>
</section>
{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if a}
  <section class="ui-panel card" aria-live="polite">
    <h3 class={a.verdict}>{a.sentence}</h3>
    {#if a.fix}<p>{a.fix}</p>{/if}
    <ul>
      {#each a.steps as s, i (i)}<li><span class="pill" class:drop={s.state === 'blocked'} class:off={s.state === 'unknown'}>{s.state === 'ok' ? t('fine') : s.state === 'blocked' ? t('stops it') : t('not known')}</span> {s.text}</li>{/each}
    </ul>
  </section>
{/if}

<style>
  form { display: flex; flex-wrap: wrap; gap: 12px; align-items: flex-end; margin-bottom: 8px; }
  .port { width: 110px; }
  h3.blocked { color: var(--danger); }
  h3.open { color: var(--ok); }
  ul { list-style: none; margin: 12px 0 0; padding: 0; display: flex; flex-direction: column; gap: 8px; font-size: 13.5px; }
</style>
