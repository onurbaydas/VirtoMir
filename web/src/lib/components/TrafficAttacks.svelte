<script lang="ts">
  // What looks like an attack in the traffic of this host's bridges (docs/traffic.md).
  import { attacks, type Attack, type AttackState } from '../flows'
  import { plural } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  let x = $state<AttackState | null>(null)
  let error = $state('')
  let busy = $state(false)
  const load = () => attacks.state().then((r) => ((x = r), (error = '')), (e) => (error = errorText(e)))
  $effect(() => {
    void router.host
    void load()
    const poll = setInterval(() => !document.hidden && void load(), 10_000)
    return () => clearInterval(poll)
  })
  async function on() {
    busy = true
    try {
      track(await attacks.on(), { success: t('VirtoMir looks for attacks now'), onSuccess: () => { busy = false; void load() }, onFailure: () => { busy = false; void load() } })
    } catch (e) {
      busy = false
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  async function change(run: () => Promise<AttackState>) {
    try {
      x = await run()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  let may = $derived(session.can('admin'))
  let own = $derived(x?.found.filter((a) => a.fromMachine) ?? [])
  let outside = $derived(x?.found.filter((a) => !a.fromMachine) ?? [])
  const when = (s: string) => new Date(s).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
</script>

{#snippet end(address: string, m: Attack['fromMachine'])}
  {#if m?.id && !m.host}<a href="/machines/{m.id}" onclick={router.link}>{m.name}</a>{:else if m}{m.name}{/if}
  <span class="mono small muted">{address}</span>
{/snippet}
{#snippet table(rows: Attack[])}
  <div class="ui-panel"><table class="t"><thead><tr><th>{t('What it looks like')}</th><th>{t('From')}</th><th>{t('To')}</th><th>{t('Last seen')}</th><th></th></tr></thead><tbody>
    {#each rows as a (`${a.rule} ${a.from} ${a.to}`)}<tr>
      <td><strong>{a.what}</strong>{#if a.severity === 1} <span class="pill drop">{t('serious')}</span>{/if}<br /><span class="small muted">{a.category} · {t('Rule {n}', { n: a.rule })}</span></td>
      <td>{@render end(a.from, a.fromMachine)}</td>
      <td>{@render end(a.to, a.toMachine)}{#if a.port}{" "}<span class="mono small">{a.protocol} {a.port}</span>{/if}</td>
      <td class="small">{when(a.last)}<br /><span class="muted">{t('{n} times', { n: a.times })}</span></td>
      <td class="right-cell">{#if may}<button class="ui-btn sm" title={t('Do not report this rule for {name} any more', { name: a.fromMachine?.name ?? a.from })} onclick={() => change(() => attacks.hush({ rule: a.rule, address: a.from, what: a.what }))}>{t('Normal here')}</button>
        <ConfirmButton label={t('Never report')} confirm={t('Keep this rule quiet for everybody')} failure={t('Not done')} run={() => change(() => attacks.hush({ rule: a.rule, what: a.what }))} />{/if}</td>
    </tr>{/each}
  </tbody></table></div>
{/snippet}

{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if x && !x.on}
  <section class="ui-panel card">
    <h2>{t('Look for attacks in the traffic')}</h2>
    <p>{t('VirtoMir listens to what passes over this host’s bridges and compares it with about 40,000 known attacks, infections and scans. It finds a machine that was broken into, and who tries.')}</p>
    <ul class="small">
      <li>{t('It only listens: nothing is blocked or changed.')}</li>
      <li>{t('It installs Suricata on this host and fetches the free rules of Emerging Threats every day.')}</li>
      <li>{t('It needs about 800 MB of memory, and processor time as traffic grows.')}</li>
      <li>{t('It cannot look into encrypted connections, only at where they go.')}</li>
    </ul>
    <button class="ui-btn primary" disabled={!may || busy} title={session.why('admin')} onclick={on}>{busy ? t('Setting it up…') : t('Look for attacks')}</button>
  </section>
{:else if x}
  <div class="bar">
    <p class="muted">{#if x.running}<span class="pill">{t('listening')}</span>{t('{rules} rules of {time} on {bridges}', { rules: x.rules.toLocaleString(), time: when(x.rulesFrom ?? ''), bridges: x.bridges.join(', ') })}
      {:else if x.error}<span class="pill drop">{t('not listening')}</span>{x.error}
      {:else}<span class="pill warn">{t('starting')}</span>{x.doing === 'Fetching the newest rules…' ? t('Fetching the newest rules…') : t('Reading the rules; this takes about half a minute.')}{/if}</p>
    {#if may}<div class="right">{#if x.found.length}<ConfirmButton label={t('Clear the list')} confirm={t('Forget all findings so far')} failure={t('Not done')} run={() => change(attacks.clear)} />{/if}
      <button class="ui-btn" onclick={() => change(attacks.off)}>{t('Stop looking')}</button></div>{/if}
  </div>
{/if}
{#if x && (x.on || x.found.length)}
  <h2>{t('From your machines')}</h2>
  {#if own.length}<p class="muted">{t('Look at these first: a machine that does this may be infected, or somebody else uses it.')}</p>{@render table(own)}
  {:else}<p class="muted">{t('Nothing so far.')}</p>{/if}
  <h2>{t('From elsewhere')}</h2>
  {#if outside.length}<p class="muted">{t('Everything that can be reached from the Internet is tried all day. It is serious when the machine also turns up above.')}</p>{@render table(outside)}
  {:else}<p class="muted">{t('Nothing so far.')}</p>{/if}
  {#if x.quiet.length}<details><summary>{t('{rules} are not reported', { rules: plural(x.quiet.length, 'rule') })}</summary>
    {#each x.quiet as q (`${q.rule} ${q.address}`)}<div class="quiet"><span class="grow">{q.what || t('Rule {n}', { n: q.rule })} <span class="mono small muted">{q.address ?? ''}</span></span>{#if may}<button class="ui-btn sm" onclick={() => change(() => attacks.hush(q, true))}>{t('Report again')}</button>{/if}</div>{/each}</details>{/if}
{/if}

<style>
  h2 {
    margin: 18px 0 6px;
    font-size: 16px;
  }
  .card h2 {
    margin-top: 0;
  }
  ul {
    margin: 8px 0 14px;
    padding-left: 18px;
  }
  .bar {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    align-items: center;
    gap: 10px;
  }
  .quiet {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 6px 0;
  }
  .grow {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }
</style>
