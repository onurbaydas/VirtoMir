<script lang="ts">
  // What the web application firewall of a published site has found, and exceptions from it
  // (docs/connections.md).
  import { errorText } from '../api'
  import { connections, exceptions, type Catch, type Caught, type Proxy } from '../connect'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  let { proxy, reload, onclose }: { proxy: Proxy; reload: () => Promise<void>; onclose: () => void } = $props()

  let caught = $state<Caught | null>(null)
  let error = $state('')
  $effect(() => {
    connections.caught(proxy.id).then((c) => (caught = c), (e) => (error = errorText(e)))
  })
  let fine = $derived(proxy.fine ?? [])
  const when = (s: string) => new Date(s).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
  // A path with unusual signs cannot be named in a rule.
  const nameable = (c: Catch) => c.paths.length < 5 && c.paths.every((p) => /^\/[A-Za-z0-9._~/@:+,-]{0,300}$/.test(p))
  const excepted = (c: Catch) => fine.some((f) => f.rule === c.rule && (!f.path || c.paths.every((p) => fine.some((g) => g.rule === c.rule && g.path === p))))
  async function save(change: Partial<Proxy>, success: string) {
    try {
      track(await connections.saveProxy({ ...$state.snapshot(proxy), ...change }, false), { success, onSuccess: () => void reload(), onFailure: () => void reload() })
      onclose()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  const except = (c: Catch, paths: string[]) =>
    save({ fine: exceptions(fine, c.rule, paths) }, t('Rule {n} makes an exception', { n: c.rule }))
</script>

<Dialog open width={760} title={t('Attacks on {name}', { name: proxy.domains[0] })} {onclose}>
  {#if error}<div class="ui-error-box">{error}</div>
  {:else if !caught}<p class="muted">{t('Loading…')}</p>
  {:else}
    <p>{caught.mode === 'watch'
        ? t('The firewall only watches. It would have stopped {n} of the {m} requests that looked odd.', { n: caught.stopped, m: caught.requests })
        : t('The firewall stopped {n} of the {m} requests that looked odd.', { n: caught.stopped, m: caught.requests })}
      {#if caught.since}<span class="muted">{t('Since {time}', { time: when(caught.since) })}</span>{/if}</p>
    <p class="muted">{t('Look through the list before it blocks: if something your site does by itself is in it, make an exception.')}</p>
    {#each caught.catches as c (c.rule)}
      <div class="row">
        <div class="what">
          <strong>{c.what}</strong> {#if c.stopped}<span class="pill {caught.mode === 'watch' ? 'warn' : 'drop'}">{caught.mode === 'watch' ? t('would be stopped: {n}', { n: c.stopped }) : t('stopped: {n}', { n: c.stopped })}</span>{/if}
          <span class="small muted">{t('Rule {rule} · {n} times · last {time}', { rule: c.rule, n: c.times, time: when(c.last) })}</span>
          <span class="small mono">{c.paths.join(' ')}</span>
          <span class="small muted">{t('From {names}', { names: c.from.join(', ') })}</span>
          {#if c.example}<details><summary class="small">{t('What it found')}</summary><p class="small mono">{c.example}</p></details>{/if}
        </div>
        {#if excepted(c)}<span class="pill">{t('exception')}</span>
        {:else}<div class="act">
          {#if nameable(c)}<button class="ui-btn sm" onclick={() => except(c, c.paths)}>{c.paths.length > 1 ? t('This is normal on these pages') : t('This is normal on this page')}</button>{/if}
          <ConfirmButton label={t('Normal everywhere')} confirm={t('Switch this rule off for the whole site')} failure={t('Not done')} run={() => except(c, [])} /></div>{/if}
      </div>
    {:else}<p class="muted">{t('Nothing so far.')}</p>{/each}
    {#if fine.length}
      <h3>{t('Exceptions')}</h3>
      {#each fine as f, i (i)}<div class="row"><span class="what small"><span>{t('Rule {n}', { n: f.rule })} <span class="mono">{f.path || t('everywhere')}</span></span></span>
        <button class="ui-btn sm" onclick={() => save({ fine: fine.filter((x) => x !== f) }, t('Rule {n} counts again', { n: f.rule }))}>{t('Remove')}</button></div>{/each}
    {/if}
  {/if}
  {#snippet footer()}<button class="ui-btn" onclick={onclose}>{t('Close')}</button>
    {#if proxy.guard === 'watch'}<button class="ui-btn primary" disabled={!caught} onclick={() => save({ guard: 'block' }, t('Attacks are stopped from now on'))}>{t('Stop attacks from now on')}</button>{/if}{/snippet}
</Dialog>

<style>
  .row {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    gap: 10px;
    padding: 8px 0;
    border-top: 1px solid var(--border);
  }
  .what {
    display: grid;
    flex: 1 1 320px;
    gap: 2px;
    min-width: 0;
    justify-items: start;
    overflow-wrap: anywhere;
  }
  .act {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  h3 {
    margin: 14px 0 4px;
    font-size: 14px;
  }
</style>
