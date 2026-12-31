<script lang="ts">
  // The containers of this host and of every server inside it or added to it, in one list.
  import { errorText } from '../../api'
  import { actionsFor, changeable, containerHref, containersHref, containersOf, portText, type Container, type ContainerAction } from '../../containers'
  import { t } from '../../i18n.svelte'
  import { router } from '../../router.svelte'
  import { servers, type ServerRow } from '../../servers.svelte'
  import { toasts } from '../../toast.svelte'
  import ContainerState from '../ContainerState.svelte'
  let found = $state<{ server: ServerRow; items: Container[]; error: string; busy: boolean }[]>([])
  let error = $state('')
  let q = $state('')
  let round = 0
  const ask = async (f: (typeof found)[number]) => {
    try {
      f.items = (await containersOf(f.server.id === 'host' ? '' : f.server.id).list()).items
      f.error = ''
    } catch (e) {
      f.error = errorText(e)
    }
    f.busy = false
  }
  async function load() {
    const mine = ++round
    try {
      const l = (await servers.list()).servers.filter((s) => s.way && (s.kind !== 'machine' || s.state === 'running'))
      if (mine !== round) return
      found = l.map((server) => ({ server, items: [], error: '', busy: true }))
      // A few at a time: every machine is asked through its agent.
      const queue = [...found]
      await Promise.all(Array.from({ length: 6 }, async () => {
        for (let f = queue.shift(); f && mine === round; f = queue.shift()) await ask(f)
      }))
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    void load()
    return () => void round++
  })
  async function act(f: (typeof found)[number], c: Container, a: ContainerAction) {
    try {
      await containersOf(f.server.id === 'host' ? '' : f.server.id).action(c, a)
    } catch (e) {
      toasts.push({ kind: 'error', title: t('{name}: not done', { name: c.name }), detail: errorText(e) })
    }
    void ask(f)
  }
  let shown = $derived(found.map((f) => ({ f, items: f.items.filter((c) => !q || `${c.name} ${c.image} ${f.server.name} ${c.ports.map(portText).join(' ')}`.toLowerCase().includes(q.toLowerCase())) })))
  const LABELS: Partial<Record<ContainerAction, string>> = { start: t('Start'), stop: t('Stop'), restart: t('Restart'), unpause: t('Resume') }
</script>

{#if error}<div class="ui-error-box">{error}</div>{/if}
<div class="bar"><input class="ui-input" type="search" bind:value={q} placeholder={t('Search by name, image or port…')} aria-label={t('Search containers')} /><span class="small muted">{found.some((f) => f.busy) ? t('Asking {n} servers…', { n: found.filter((f) => f.busy).length }) : ''}</span></div>
{#each shown.filter((x) => x.items.length) as { f, items } (f.server.id)}
  <section class="ui-panel card">
    <div class="card-head"><h3><a href={router.scoped(containersHref(f.server.id === 'host' ? '' : f.server.id))} onclick={router.link}>{f.server.name}</a> <span class="tag">{f.server.kind === 'host' ? t('this host') : f.server.kind === 'machine' ? t('machine') : t('server')}</span></h3></div>
    <table class="t"><tbody>
      {#each items as c (c.engine + c.id)}
        <tr><td><a href={router.scoped(containerHref(c, '', f.server.id === 'host' ? '' : f.server.id))} onclick={router.link}><strong>{c.name}</strong></a><br /><span class="mono small muted">{c.image}</span></td><td><ContainerState {c} /></td><td class="mono small">{c.ports.map(portText).join(', ')}</td>
          <td class="right-cell">{#if changeable(c)}{#each actionsFor(c.state).filter((a) => LABELS[a]) as a (a)}<button class="ui-btn sm" onclick={() => act(f, c, a)}>{LABELS[a]}</button>{/each}{/if}</td></tr>
      {/each}
    </tbody></table>
  </section>
{/each}
{#if found.length && !found.some((f) => f.busy || f.items.length)}<p class="muted">{t('No containers anywhere yet.')}</p>{/if}
{#if found.some((f) => f.error)}<details class="ui-panel card"><summary>{t('{n} servers could not be asked', { n: found.filter((f) => f.error).length })}</summary>{#each found.filter((f) => f.error) as f (f.server.id)}<p class="small"><strong>{f.server.name}</strong> {f.error}</p>{/each}</details>{/if}
