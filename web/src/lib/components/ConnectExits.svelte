<script lang="ts">
  // Servers that others send their connections through (SOCKS5 and HTTP): who may, and where to.
  import { SvelteMap } from 'svelte/reactivity'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import { connections, exitLacks, netsOf, shareable, type Exit, type ExitState, type Facts, type PrivateNetwork } from '../connect'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import type { ServerRow } from '../servers.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  let { exits, networks, rows, name, reload }: { exits: Exit[]; networks: PrivateNetwork[]; rows: ServerRow[]; name: (id: string) => string; reload: () => Promise<void> } = $props()

  const live = new SvelteMap<string, ExitState | string>()
  const ask = (id: string) => connections.exitState(id).then((s) => live.set(id, s), (e) => live.set(id, errorText(e)))
  let ids = $derived(exits.map((x) => x.server).join(' '))
  $effect(() => {
    const now = ids.split(' ').filter(Boolean)
    const all = () => !document.hidden && now.forEach((id) => void ask(id))
    all()
    const timer = setInterval(all, 10000)
    return () => clearInterval(timer)
  })

  let free = $derived(rows.filter((s) => !exits.some((x) => x.server === s.id)))
  let form = $state<{ known: boolean; server: string; port: number; allow: string[]; more: string; inside: boolean } | null>(null)
  let facts = $state<Facts | string>('')
  async function look(server: string) {
    facts = ''
    try {
      const f = await connections.look(server)
      if (form?.server === server) facts = f
    } catch (e) {
      if (form?.server === server) facts = errorText(e)
    }
  }
  function open(x?: Exit) {
    form = { known: !!x, server: x?.server ?? free[0]?.id ?? '', port: x?.port ?? 1080, allow: [...(x?.allow ?? [])], more: '', inside: !!x?.inside }
    if (form.server) void look(form.server)
  }
  // A private network first: what goes through it is encrypted on the way to the server.
  let choices = $derived([...new Set([
    ...networks.filter((n) => n.members.some((m) => m.server === form?.server)).map((n) => n.cidr),
    ...(typeof facts === 'string' ? [] : shareable(facts)),
    ...(form?.allow ?? []),
  ])])
  const body = (f: NonNullable<typeof form>): Exit => ({ server: f.server, port: f.port, allow: [...new Set([...f.allow, ...netsOf(f.more)])], inside: f.inside })
  const LACKS = $derived({ '': '', server: t('Choose a server'), port: t('Enter a port between 1 and 65535'), allow: t('Say which networks may use it') })
  let lacks = $derived(form ? LACKS[exitLacks(body(form))] : '')
  async function save() {
    const x = body($state.snapshot(form)!)
    try {
      const after = () => (void reload(), void ask(x.server))
      track(await connections.saveExit(x), { success: t('{name} is a way out', { name: name(x.server) }), onSuccess: after, onFailure: after })
      form = null
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
</script>

<div class="bar"><p class="muted">{t('Let browsers, scripts and machines without internet send their connections through a server. They then appear to come from there.')}</p>
  <button class="ui-btn primary" disabled={!free.length} onclick={() => open()}><Plus size={14} /> {t('Add a way out')}</button></div>
{#if exits.length}<div class="ui-panel" style="overflow-x: auto"><table class="t"><thead><tr><th>{t('Server')}</th><th>{t('Who may use it')}</th><th>{t('Leads to')}</th><th>{t('State')}</th><th></th></tr></thead><tbody>
  {#each exits as x (x.server)}{@const s = live.get(x.server)}{@const st = typeof s === 'object' ? s : undefined}
    <tr><td><strong>{name(x.server)}</strong>{#each st?.addresses ?? [] as a (a)}<br /><span class="small muted mono">{a.includes(':') ? `[${a}]` : a}:{x.port}</span>{:else}<br /><span class="small muted mono">:{x.port}</span>{/each}</td>
      <td class="mono small">{x.allow.join(', ')}</td>
      <td>{x.inside ? t('the internet and the networks inside') : t('the internet')}</td>
      <td>{#if typeof s === 'string'}<span class="pill drop" title={s}>{t('no answer')}</span>
        {:else if st?.running}<span class="pill">{t('running')}</span><br /><span class="small muted">{t('{n} connected now', { n: st.connections })}</span>
        {:else if st}<span class="pill drop" title={st.why}>{t('not running')}</span>{/if}</td>
      <td class="right-cell"><button class="ui-btn sm" onclick={() => open(x)}>{t('Edit')}</button>
        <ConfirmButton label={t('Delete')} confirm={t('Nobody gets out through {name} any more', { name: name(x.server) })} failure={t('Not done')} run={async () => void track(await connections.deleteExit(x.server, typeof s === 'string'), { success: t('The way out is gone'), onSuccess: () => void reload(), onFailure: () => void reload() })} /></td></tr>{/each}
</tbody></table></div>
<p class="hint">{t('Enter it as a SOCKS5 or HTTP proxy, for example:')} <code>curl -x socks5h://{(() => { const s = live.get(exits[0].server); return typeof s === 'object' && s.addresses[0] ? s.addresses[0] : '192.168.1.10' })()}:{exits[0].port} https://example.com</code></p>
{:else}<div class="ui-panel card"><p>{t('No server is a way out yet.')}</p></div>{/if}

<Dialog open={!!form} title={form?.known ? name(form.server) : t('Add a way out')} onclose={() => (form = null)}>
  {#if form}<div class="deck-form">
    <div class="row"><label class="ui-field"><span class="label">{t('Server')}</span><select class="ui-input" disabled={form.known} value={form.server} onchange={(e) => { form!.server = e.currentTarget.value; form!.allow = []; void look(form!.server) }}>{#each form.known ? rows.filter((r) => r.id === form!.server) : free as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select></label>
      <label class="ui-field"><span class="label">{t('On this port')}</span><input class="ui-input mono" type="number" min="1" max="65535" bind:value={form.port} /></label></div>
    <fieldset class="ui-field"><legend class="label">{t('Who may use it')}</legend>
      {#each choices as n (n)}<label class="check"><input type="checkbox" value={n} bind:group={form.allow} /> <span class="mono">{n}</span></label>{/each}
      <input class="ui-input mono" bind:value={form.more} placeholder={t('another network or address')} aria-label={t('another network or address')} /></fieldset>
    <p class="hint">{t('There is no password: these protocols send it unprotected. From outside, use a private network.')}</p>
    <label class="check"><input type="checkbox" bind:checked={form.inside} /> {t('It also leads to the networks inside that the server reaches')}</label>
    <p class="hint">{t('It never leads to the server itself.')}</p>
    {#if lacks}<p class="hint">{lacks}</p>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (form = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!!lacks} onclick={save}>{t('Save')}</button>{/snippet}
</Dialog>
