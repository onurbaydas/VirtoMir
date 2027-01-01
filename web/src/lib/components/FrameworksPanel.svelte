<script lang="ts">
  // The standards tab of the compliance page (ADR-0102).
  import Download from '@lucide/svelte/icons/download'
  import { errorText } from '../api'
  import { count, frameworks, say, WHERE, type ControlStatus, type FrameworksView } from '../frameworks'
  import { t } from '../i18n.svelte'
  import '../deck.css'
  import { router } from '../router.svelte'

  let v = $state<FrameworksView | null>(null)
  let error = $state('')
  let pick = $state('kvkk')
  let shown = $derived(v?.frameworks.find((f) => f.id === pick) ?? v?.frameworks[0])
  let evidence = $derived(new Map((v?.evidence ?? []).map((e) => [e.id, e])))

  const STATES: Record<ControlStatus, { label: string; cls: string }> = {
    pass: { label: t('Shown'), cls: '' },
    warn: { label: t('Partly'), cls: 'warn' },
    fail: { label: t('Missing'), cls: 'drop' },
    error: { label: t('Not known'), cls: 'warn' },
    yours: { label: t('Up to you'), cls: 'off' },
  }

  async function save() {
    if (!shown) return
    const id = shown.id
    try {
      const a = document.createElement('a')
      a.href = URL.createObjectURL(await frameworks.csv(id))
      a.download = `virtomir-${id}.csv`
      a.click()
      setTimeout(() => URL.revokeObjectURL(a.href), 10_000)
    } catch (e) {
      error = errorText(e)
    }
  }

  $effect(() => {
    frameworks.get().then((x) => (v = x), (e) => (error = errorText(e)))
  })
</script>

{#if error}
  <div class="ui-error-box">{error}</div>
{:else if !v || !shown}
  <p class="muted">{t('Loading…')}</p>
{:else}
  <div class="deck"><section class="ui-panel card">
    <p class="muted">{t('What {host} can show an auditor, and what is left to you. This is no certificate: a standard also asks about people, rooms and the systems inside the machines.', { host: v.host })}</p>
    <div class="head">
      <label>{t('Standard')}
        <select class="ui-input" bind:value={pick}>
          {#each v.frameworks as f (f.id)}<option value={f.id}>{f.name}</option>{/each}
        </select>
      </label>
      <span class="pill">{t('Shown')}: {count(shown, 'pass')}</span>
      <span class="pill warn">{t('Partly')}: {count(shown, 'warn', 'error')}</span>
      <span class="pill drop">{t('Missing')}: {count(shown, 'fail')}</span>
      <span class="pill off">{t('Up to you')}: {count(shown, 'yours')}</span>
      <button class="ui-btn" onclick={save}><Download size={14} /> {t('Download as CSV')}</button>
    </div>
    <p class="muted small">{shown.scope}</p>
    <ul class="controls">
      {#each shown.controls as c (c.title + (c.ref ?? ''))}
        <li>
          <span class="pill {STATES[c.status].cls}">{STATES[c.status].label}</span>
          <div>
            <strong>{c.ref ? `${c.ref} ` : ''}{c.title}</strong>
            {#each c.evidence as id (id)}
              {@const e = evidence.get(id)}
              {#if e}
                <p class="small"><span class="dot {e.status}" aria-label={STATES[e.status].label}></span> {say(e.title)} <span class="muted">· {e.detail}</span>
                  {#if e.status !== 'pass' && WHERE[id]}<a href={router.scoped(WHERE[id])}>{t('Change it')}</a>{/if}</p>
              {/if}
            {/each}
            {#if c.yours}<p class="muted small">{t('Left to you')}: {say(c.yours)}</p>{/if}
          </div>
        </li>
      {/each}
    </ul>
  </section></div>
{/if}

<style>
  p { margin: 0 0 4px; }
  .head { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; margin: 10px 0; }
  select { width: auto; }
  .controls { list-style: none; margin: 0; padding: 0; }
  .controls li { display: grid; grid-template-columns: 96px 1fr; gap: 12px; padding: 10px 0; border-top: 1px solid var(--border); }
  .controls .pill { justify-self: start; align-self: start; }
  .dot { display: inline-block; width: 9px; height: 9px; background: var(--warn); }
  .dot.pass { background: var(--ok); }
  .dot.fail { background: var(--danger); }
  @media (max-width: 600px) {
    .controls li { grid-template-columns: 1fr; gap: 6px; }
  }
</style>
