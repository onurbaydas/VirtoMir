<script lang="ts">
  // Switching hosts off that have nothing to do, and on again. Mirrors internal/api/resilience_power.go.
  import Moon from '@lucide/svelte/icons/moon'
  import Power from '@lucide/svelte/icons/power'
  import { errorText } from '../api'
  import { ago } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { resilience, type HostPower } from '../resilience'
  import { session } from '../session.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  const WAITS = [30, 60, 120, 240, 480]
  let p = $state<HostPower | null>(null)
  let error = $state('')
  let saving = $state(false)
  let admin = $derived(session.can('admin'))

  async function run(f: () => Promise<HostPower>) {
    try {
      p = await f()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void run(resilience.power)
    const timer = setInterval(() => void run(resilience.power), 15_000)
    return () => clearInterval(timer)
  })

  async function save(change: { auto?: boolean; idleMinutes?: number; gather?: boolean; maySleep?: string[] }) {
    if (!p) return
    saving = true
    const now = { auto: p.auto, idleMinutes: p.idleMinutes, gather: p.gather, maySleep: p.hosts.filter((h) => h.maySleep).map((h) => h.id) }
    await run(() => resilience.savePower({ ...now, ...change }))
    saving = false
  }
  const allow = (id: string, on: boolean) => save({ maySleep: p!.hosts.filter((h) => (h.id === id ? on : h.maySleep)).map((h) => h.id) })

  async function sleep(id: string) {
    await resilience.sleep(id)
    await run(resilience.power)
  }
  async function empty(id: string, name: string, self: boolean) {
    const { job } = await resilience.sleep(id, true)
    if (job) track(job, { success: t('{name} is empty and goes off', { name }), host: self ? undefined : id })
    await run(resilience.power)
  }
  async function wake(id: string, name: string) {
    track(await resilience.wake(id), { success: t('{name} is on', { name }) })
    await run(resilience.power)
  }
</script>

{#if p?.clustered}
  <section class="ui-panel card">
    <h3>{t('Switch empty hosts off')}</h3>
    <p class="muted">{t('A host on which nothing runs can be switched off to save power. It is switched on again through its BMC or its network card, by you or when the other hosts fill up.')}</p>
    {#if error}<div class="ui-error-box">{error}</div>{/if}
    <div class="actions">
      <label class="ui-switch">
        <input type="checkbox" checked={p.auto} disabled={!admin || saving} onchange={(e) => save({ auto: e.currentTarget.checked })} />
        <span>{t('Do this by itself for the hosts ticked below')}</span>
      </label>
      <label>{t('after')}
        <select class="ui-input" value={p.idleMinutes} disabled={!admin || saving} onchange={(e) => save({ idleMinutes: +e.currentTarget.value })}>
          {#each WAITS.includes(p.idleMinutes) ? WAITS : [p.idleMinutes, ...WAITS] as m (m)}
            <option value={m}>{m < 60 ? t('{n} minutes with nothing to do', { n: m }) : t('{n} hours with nothing to do', { n: m / 60 })}</option>
          {/each}
        </select>
      </label>
      <label class="ui-switch">
        <input type="checkbox" checked={p.gather} disabled={!admin || saving || !p.auto} onchange={(e) => save({ gather: e.currentTarget.checked })} />
        <span>{t('When the others have room, move machines together so that a ticked host gets empty')}</span>
      </label>
    </div>
    <table class="t">
      <thead><tr><th>{t('By itself')}</th><th>{t('Host')}</th><th>{t('State')}</th><th>{t('Switched on through')}</th><th></th></tr></thead>
      <tbody>
        {#each p.hosts as h (h.id)}
          <tr>
            <td><input type="checkbox" aria-label={t('Let VirtoMir switch {name} off by itself', { name: h.name })} checked={h.maySleep} disabled={!admin || saving} onchange={(e) => allow(h.id, e.currentTarget.checked)} /></td>
            <td>{h.name}</td>
            <td>
              {#if h.asleep}
                <span class="pill off">{t('Switched off')}</span>
                <span class="muted small">{h.since ? ago(Date.now() - Date.parse(h.since)) : ''}{h.by ? ` · ${h.by}` : ''}</span>
              {:else if !h.awake}
                <span class="pill drop">{t('Does not answer')}</span>
              {:else if h.blockers.length}
                <span class="pill">{t('Stays on')}</span>
                <ul class="muted small">{#each h.blockers as b (b)}<li>{b}</li>{/each}</ul>
              {:else}
                <span class="pill warn">{t('Nothing to do')}</span>
                {#if h.stays}<span class="muted small">{t('One host always stays on; by itself VirtoMir keeps this one.')}</span>{/if}
              {/if}
            </td>
            <td>
              {h.ways.join(', ') || '—'}
              {#if h.ways.length && !h.proven}<p class="muted small">{t('Not tried yet. Switch it off and on here once; until that worked VirtoMir does not do it by itself.')}</p>{/if}
            </td>
            <td>
              {#if h.awake && h.canEmpty}
                <ConfirmButton label={t('Empty and switch off')} confirm={h.proven ? t('Move the machines of {name} to other hosts and switch it off?', { name: h.name }) : t('Move the machines of {name} away and switch it off? Switching it on from here has not been tried yet', { name: h.name })}
                  icon={Moon} run={() => empty(h.id, h.name, h.self)} disabled={!admin} title={session.why('admin')} failure={t('{name} was not switched off', { name: h.name })} />
              {:else if h.awake}
                <ConfirmButton label={t('Switch off')} confirm={h.proven ? t('Switch {name} off?', { name: h.name }) : t('Switch {name} off? Switching it on from here has not been tried yet', { name: h.name })}
                  icon={Moon} run={() => sleep(h.id)} disabled={!admin || h.blockers.length > 0} title={session.why('admin')} failure={t('{name} was not switched off', { name: h.name })} />
              {:else}
                <ConfirmButton label={t('Switch on')} confirm={t('Switch {name} on?', { name: h.name })} icon={Power} run={() => wake(h.id, h.name)}
                  disabled={!admin || !h.ways.length} title={session.why('admin')} failure={t('{name} was not switched on', { name: h.name })} />
              {/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </section>
{:else if error}
  <div class="ui-error-box">{error}</div>
{/if}

<style>
  p {
    margin: 0 0 6px;
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 16px;
    margin: 8px 0 12px;
  }
  select {
    width: auto;
  }
  ul {
    margin: 4px 0 0;
    padding-left: 16px;
  }
  td {
    vertical-align: top;
  }
</style>
