<script lang="ts">
  // "Why is it slow?": one sentence, one remedy and what it was concluded from. With a uuid for
  // a machine, without for the host. It looks when asked; nothing is measured in the background.
  import Stethoscope from '@lucide/svelte/icons/stethoscope'
  import { errorText } from '../api'
  import { applyAction, changeText, diagnosis, say, sure, type Action, type Answer, type Finding } from '../diagnose'
  import { t } from '../i18n.svelte'
  import { list } from '../reply'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  let { uuid, name }: { uuid?: string; name: string } = $props()

  let answer = $state.raw<Answer | null>(null)
  let busy = $state(false)
  let error = $state('')
  let asked = 0

  // Another machine on the same page: the old answer is not about it. Derived, because the page
  // reads its machine again and again and that must not clear the answer.
  const about = $derived(uuid)
  $effect(() => {
    void about
    answer = null
    error = ''
    busy = false
    asked++
  })

  async function look() {
    const mine = ++asked
    busy = true
    error = ''
    try {
      const a = await diagnosis(uuid)
      if (mine === asked) answer = a
    } catch (e) {
      if (mine === asked) error = errorText(e)
    } finally {
      if (mine === asked) busy = false
    }
  }

  const may = (a: Action) => (a.role === 'admin' ? session.can('admin') || session.may(uuid, 'can_edit') : a.role === 'operator' ? session.can('operator') || session.may(uuid, 'can_operate') : true)

  async function apply(a: Action) {
    if (!uuid) return
    const later = await applyAction(a, uuid)
    toasts.push({ kind: 'info', title: say(a.label), detail: later ? t('It is running: the change applies from its next start.') : t('Done. Look again in a minute to see whether it helped.') })
    answer = null
  }

  const who = $derived(new Map(uuid ? [[uuid, name]] : []))
  let first = $derived(list(answer?.causes)[0])
  let others = $derived([...list(answer?.causes).slice(1), ...list(answer?.hints)])
</script>

{#snippet remedy(f: Finding)}
  <p class="remedy">{say(f.remedy)}</p>
  {#if f.evidence.length}
    <dl>{#each f.evidence as e, i (i)}<dt>{say(e.what)}</dt><dd class="mono num">{e.value}</dd>{/each}</dl>
  {/if}
  {#if f.action}
    {@const a = f.action}
    {#if a.kind === 'link' && a.href}
      <a class="ui-btn sm" href={router.scoped(a.href)} onclick={router.link}>{say(a.label)}</a>
    {:else if a.kind !== 'link' && uuid}
      <ConfirmButton label={say(a.label)} confirm={t('Click again to apply')} run={() => apply(a)} disabled={!may(a)} title={may(a) ? undefined : session.why(a.role ?? 'admin')} failure={t('Not applied')} />
      {#if !may(a)}<small class="why">{session.why(a.role ?? 'admin')}</small>{/if}
    {/if}
  {/if}
{/snippet}

<section class="ui-panel slow" class:spaced={!!uuid}>
  <header>
    <div>
      <h2><Stethoscope size={16} /> {t('Why is it slow?')} <small class="chip">{t('beta')}</small></h2>
      <p class="sub">{uuid ? t('Looks at the processor, memory, disks, network and recent changes of {name}. Nothing is changed.', { name }) : t('Looks at the processors, memory, disks, network and recent changes of this host. Nothing is changed.')}</p>
    </div>
    <button class="ui-btn sm" class:primary={!answer} disabled={busy} onclick={look}>{busy ? t('Looking…') : answer ? t('Look again') : t('Find out')}</button>
  </header>

  <div aria-live="polite">
    {#if error}
      <div class="ui-error-box">{error}</div>
    {:else if answer}
      {#if first}
        <div class="first">
          <p class="cause">{say(first.cause)}</p>
          <span class="badge-brutal {first.confidence >= 80 ? 'danger' : 'warn'}" title={t('{n} % sure', { n: first.confidence })}>{sure(first.confidence)}</span>
        </div>
        {@render remedy(first)}
      {:else if answer.state === 'off'}
        <p class="cause">{t('The machine is off, so there is nothing to measure.')}</p>
      {:else}
        <p class="cause">{t('Nothing found that slows it down from the outside.')}</p>
        <p class="remedy">{t('The cause may be inside the operating system or in another system it waits for.')}</p>
      {/if}

      {#if others.length}
        <h3>{first ? t('Also worth a look') : t('It could be faster')}</h3>
        {#each others as f (f.code + f.cause.t + JSON.stringify(f.cause.v ?? {}))}
          <details><summary>{say(f.cause)} <small title={t('{n} % sure', { n: f.confidence })}>{sure(f.confidence)}</small></summary>{@render remedy(f)}</details>
        {/each}
      {/if}

      {#if list(answer.changes).length}
        <h3>{t('Changed shortly before')}</h3>
        <ul>
          {#each answer.changes as c, i (i)}
            <li><span class="mono">{new Date(c.time).toLocaleString()}</span> {changeText(c, who)}{#if c.user} · {c.user}{/if}</li>
          {/each}
        </ul>
      {/if}

      <details>
        <summary>{t('What was measured')}</summary>
        <dl>{#each list(answer.looked) as e, i (i)}<dt>{say(e.what)}</dt><dd class="mono num">{e.value}</dd>{/each}</dl>
        {#each list(answer.missing) as m, i (i)}<p class="why">{say(m)}</p>{/each}
      </details>
    {/if}
  </div>
</section>

<style>
  .slow { padding: 16px; }
  .spaced { margin-bottom: 20px; }
  header { display: flex; justify-content: space-between; gap: 12px; align-items: flex-start; }
  h2 { display: flex; align-items: center; gap: 8px; font-size: 15px; margin: 0; }
  h3 { font-size: 13px; margin: 16px 0 6px; }
  .sub, .why { color: var(--text-3); font-size: 12.5px; margin: 4px 0 0; }
  .first { display: flex; gap: 12px; align-items: flex-start; justify-content: space-between; margin-top: 14px; }
  .cause { font-weight: 600; margin: 14px 0 0; }
  .first .cause { margin: 0; }
  .remedy { color: var(--text-2); margin: 6px 0 10px; }
  dl { display: grid; grid-template-columns: auto 1fr; gap: 4px 16px; margin: 8px 0 12px; font-size: 12.5px; }
  dt { color: var(--text-3); }
  dd { margin: 0; overflow-wrap: anywhere; }
  details { border-top: 1px solid var(--border); padding: 8px 0; }
  details:last-child { margin-top: 12px; }
  summary { cursor: pointer; font-size: 13px; }
  summary small { color: var(--text-3); }
  ul { margin: 0; padding-left: 18px; font-size: 13px; color: var(--text-2); }
</style>
