<script lang="ts">
  // Firewall rules proposed from what was seen for one machine. The admin takes out what does
  // not belong; applying is a trial that undoes itself.
  import { formatBytes, plural } from '../format'
  import { partyName, service, traffic, type Overview, type Proposal } from '../flows'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { session } from '../session.svelte'

  let { o, onchange }: { o: Overview; onchange: (o: Overview) => void } = $props()
  let mine = $derived(o.machines.filter((m) => !m.host).sort((a, b) => a.name.localeCompare(b.name)))
  let uuid = $state('')
  let days = $state(28)
  let p = $state<Proposal | null>(null)
  let off = $state<number[]>([])
  let port = $state('')
  let error = $state('')
  let busy = $state(false)
  $effect(() => {
    if (uuid || !mine.length) return
    // Begin with one that is known to matter: a machine with a tag.
    uuid = (mine.find((m) => o.tags.some((x) => x.members.includes(m.id))) ?? mine[0]).id
  })
  $effect(() => {
    const [u, d] = [uuid, days]
    p = null
    if (!u) return
    traffic.propose(u, d).then((r) => {
      if (u !== uuid || d !== days) return
      p = r
      off = []
      port = r.ports[0]?.id ?? ''
      error = ''
    }).catch((e) => (error = errorText(e)))
  })
  let taken = $derived(p ? p.rules.filter((_, i) => !off.includes(i)) : [])
  let names = $derived(Object.fromEntries(o.machines.map((m) => [m.id, m.name])))
  let why = $derived(!session.can('admin') ? session.why('admin') : o.trial ? t('Keep or undo the change that waits first.') : !taken.length ? t('Choose at least one rule.') : '')
  async function apply() {
    busy = true
    try {
      onchange(await traffic.apply(uuid, taken.map(({ direction, action, protocol, remote, ports, comment }) => ({ direction, action, protocol, remote, ports, comment })), port))
      error = ''
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<div class="bar">
  <div class="right">
    <select class="ui-input" bind:value={uuid} aria-label={t('Machine')}>{#each mine as m (m.id)}<option value={m.id}>{m.name}</option>{:else}<option value="">{t('No machines on this host.')}</option>{/each}</select>
    <select class="ui-input" bind:value={days} aria-label={t('Period')}><option value={7}>{t('Last 7 days')}</option><option value={28}>{t('Last 28 days')}</option></select>
  </div>
</div>
{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if p}
  <section class="ui-panel card scroll">
    <h3>{p.sentence}</h3>
    {#each p.warnings as x (x)}<p class="warn">{x}</p>{/each}
    {#if p.rules.length}
      <table class="t">
        <thead><tr><th>{t('Allow')}</th><th>{t('From')}</th><th>{t('Service')}</th><th class="right-cell">{t('Connections')}</th><th class="right-cell">{t('Amount')}</th><th>{t('Last seen')}</th></tr></thead>
        <tbody>
          {#each p.rules as r, i (i)}
            <tr class:disabled={off.includes(i)}>
              <td><input type="checkbox" checked={!off.includes(i)} aria-label={`${r.source} ${r.protocol} ${r.ports ?? ''}`} onchange={() => (off = off.includes(i) ? off.filter((x) => x !== i) : [...off, i])} /></td>
              <td>{r.source}{#if r.remote && r.remote !== r.source}{' '}<span class="muted small">{r.remote}</span>{/if}</td><td>{r.protocol} {r.ports ?? ''}</td>
              <td class="right-cell">{r.conns}</td><td class="right-cell">{r.bytes ? formatBytes(r.bytes) : '–'}</td><td>{new Date(r.last).toLocaleString()}</td>
            </tr>
          {/each}
        </tbody>
      </table>
      {#if p.ports.length}
        <label class="ui-field"><span class="label">{t('Where the rules go')}</span>
          <select class="ui-input" bind:value={port}>{#each p.ports as x (x.id)}<option value={x.id}>{t('A new security group for {address}', { address: x.ip ?? x.id })}</option>{/each}<option value="">{t("The machine's firewall")}</option></select></label>
      {/if}
      <div class="foot">
        <button class="ui-btn primary" disabled={busy || !!why} title={why} onclick={apply}>{t('Try these rules')}</button>
        <span class="muted small">{why || t('Everything else that wants in is blocked. The old firewall comes back after two minutes unless you keep the new one.')}</span>
      </div>
    {/if}
  </section>
  {#if p.skipped.length}
    <details class="ui-panel card">
      <summary>{t('Seen but not proposed')} · {plural(p.skipped.length, 'entry', 'entries')}</summary>
      <table class="t"><tbody>{#each p.skipped.slice(0, 100) as f, i (i)}<tr><td>{partyName(f.from, names)}</td><td>{service(f)}</td><td class="muted">{f.reason}</td></tr>{/each}</tbody></table>
    </details>
  {/if}
{/if}

<style>
  .bar .ui-input { width: auto; }
  .scroll { overflow-x: auto; }
  .warn { color: var(--warn); font-size: 13px; margin: 4px 0; }
  .foot { display: flex; align-items: center; gap: 12px; margin-top: 12px; flex-wrap: wrap; }
  summary { cursor: pointer; font-size: 13.5px; }
</style>
