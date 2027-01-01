<script lang="ts">
  // Alerts that belong together, as one incident each: the probable root first, what follows
  // from it below, and what was changed shortly before.
  import { errorText } from '../api'
  import { changeText, incidents, say, sure, type Incident } from '../diagnose'
  import { t } from '../i18n.svelte'
  import { list } from '../reply'

  let items = $state.raw<Incident[]>([])
  let silent = $state.raw<string[]>([])
  let loaded = $state(false)
  let error = $state('')
  let past = $state(false)

  async function load() {
    try {
      const r = await incidents()
      items = list(r.incidents)
      silent = list(r.silent)
      error = ''
    } catch (e) {
      error = errorText(e)
    }
    loaded = true
  }
  $effect(() => {
    void load()
    const timer = setInterval(() => void load(), 30_000)
    return () => clearInterval(timer)
  })

  let shown = $derived(items.filter((i) => past || !i.ended))
  let ended = $derived(items.filter((i) => i.ended).length)
  const names = (i: Incident) => new Map(i.alerts.filter((a) => a.subjectId).map((a) => [a.subjectId!, a.subject]))
  const when = (s: string) => new Date(s).toLocaleString()
</script>

<section class="ui-panel box">
  <header>
    <div>
      <h2>{t('Incidents')} <small class="chip">{t('beta')}</small></h2>
      <p class="sub">{t('Alerts that belong together, with the likely cause first.')}</p>
    </div>
    {#if ended}<label class="past"><input type="checkbox" bind:checked={past} /> {t('Show the {n} that are over', { n: ended })}</label>{/if}
  </header>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if silent.length}<p class="sub">{t('No answer from {hosts}; their alerts are missing here.', { hosts: silent.join(', ') })}</p>{/if}
  {#if loaded && !error && !shown.length}<p class="sub">{t('Nothing is wrong right now.')}</p>{/if}
  {#each shown as i (i.id)}
    <article class:over={!!i.ended}>
      <div class="top">
        <strong>{say(i.cause)}</strong>
        {#if i.alerts.length > 1}<span class="badge-brutal {i.severity === 'critical' ? 'danger' : 'warn'}" title={t('{n} % sure', { n: i.confidence })}>{sure(i.confidence)}</span>{/if}
      </div>
      <p class="sub"><span class="mono">{when(i.started)}</span>{#if i.ended} – <span class="mono">{when(i.ended)}</span>{/if}</p>
      <ul>
        {#each i.alerts as a (`${a.hostId}/${a.id}`)}
          <li class:root={a.id === i.root.id && a.hostId === i.root.hostId}>{a.message}{#if a.host}<span class="sub"> · {a.host}</span>{/if}</li>
        {/each}
      </ul>
      {#if list(i.changes).length}
        <p class="sub">{t('Changed shortly before')}</p>
        <ul>
          {#each i.changes as c, n (n)}
            <li><span class="mono">{when(c.time)}</span> {changeText(c, names(i))}{#if c.user} · {c.user}{/if}</li>
          {/each}
        </ul>
      {/if}
    </article>
  {/each}
</section>

<style>
  .box { padding: 16px; }
  header, .top { display: flex; justify-content: space-between; gap: 12px; align-items: flex-start; }
  h2 { font-size: 15px; margin: 0; }
  .sub { color: var(--text-3); font-size: 12.5px; margin: 4px 0 0; }
  .past { font-size: 12.5px; color: var(--text-2); display: flex; gap: 6px; align-items: center; }
  article { border-top: 1px solid var(--border); padding: 12px 0 4px; margin-top: 12px; }
  .over { opacity: 0.7; }
  ul { margin: 6px 0 8px; padding-left: 18px; font-size: 13px; color: var(--text-2); }
  .root { color: var(--text); font-weight: 600; }
</style>
