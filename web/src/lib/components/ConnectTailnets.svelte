<script lang="ts">
  // Servers in a tailnet (Tailscale or Headscale): what they offer, who else is there, and the
  // link to sign in with where no key was given.
  import { SvelteMap } from 'svelte/reactivity'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import { connections, netsOf, shareable, type Facts, type Tailnet, type TailnetState } from '../connect'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import type { ServerRow } from '../servers.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  let { tailnets, rows, name, reload }: { tailnets: Tailnet[]; rows: ServerRow[]; name: (id: string) => string; reload: () => Promise<void> } = $props()

  const live = new SvelteMap<string, TailnetState | string>()
  const ask = (id: string) => connections.tailnetState(id).then((s) => live.set(id, s), (e) => live.set(id, errorText(e)))
  let ids = $derived(tailnets.map((x) => x.server).join(' '))
  $effect(() => {
    const now = ids.split(' ').filter(Boolean)
    const all = () => !document.hidden && now.forEach((id) => void ask(id))
    all()
    const timer = setInterval(all, 10000)
    return () => clearInterval(timer)
  })

  let free = $derived(rows.filter((s) => !tailnets.some((x) => x.server === s.id)))
  let form = $state<{ known: boolean; server: string; own: boolean; control: string; key: string; routes: string[]; more: string; exit: boolean; accept: boolean } | null>(null)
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
  function open(x?: Tailnet) {
    // The next one most likely goes where the others are.
    const control = (x ?? tailnets[0])?.control ?? ''
    form = { known: !!x, server: x?.server ?? free[0]?.id ?? '', own: !!control, control, key: '', routes: [...(x?.routes ?? [])], more: '', exit: !!x?.exit, accept: !!x?.accept }
    if (form.server) void look(form.server)
  }
  let choices = $derived([...new Set([...(typeof facts === 'string' ? [] : shareable(facts)), ...(form?.routes ?? [])])])
  let lacks = $derived(
    !form ? ''
    : !form.server ? t('Choose a server')
    : typeof facts === 'string' ? facts ? t('A chosen server does not answer') : t('Looking at the servers…')
    : form.own && !/^https?:\/\/[^\s/]+/.test(form.control.trim()) ? t('Enter the address of your Headscale') : '')
  async function save() {
    const { server, own, control, key, routes, more, exit, accept } = $state.snapshot(form)!
    try {
      const job = await connections.saveTailnet({ server, control: own ? control.trim() : '', key: key.trim() || undefined, routes: [...new Set([...routes, ...netsOf(more)])], exit, accept })
      const after = () => (void reload(), void ask(server))
      track(job, { success: t('The tailnet is set up on {name}', { name: name(server) }), onSuccess: after, onFailure: after })
      form = null
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
</script>

<div class="bar"><p class="muted">{t('Let servers into your tailnet, with Tailscale or a Headscale of your own. They and the networks behind them are then reached from all your devices, without opening a port.')}</p>
  <button class="ui-btn primary" disabled={!free.length} onclick={() => open()}><Plus size={14} /> {t('Let a server in')}</button></div>
{#if tailnets.length}{#each tailnets as x (x.server)}{@const s = live.get(x.server)}{@const st = typeof s === 'object' ? s : undefined}
  <div class="ui-panel card">
    <div class="bar"><div><strong>{name(x.server)}</strong>
        {#if typeof s === 'string'}<span class="pill drop" title={s}>{t('no answer')}</span>
        {:else if st?.state === 'Running'}<span class="pill">{t('in the tailnet')}</span>
        {:else if st?.signIn}<span class="pill warn">{t('waits for your sign-in')}</span>
        {:else if st?.state === 'NeedsMachineAuth'}<span class="pill warn">{t('waits for approval')}</span>
        {:else if st}<span class="pill off">{t('not connected')}</span>{/if}
        <br /><span class="small muted mono">{[x.control || 'Tailscale', st?.name, ...(st?.addresses ?? [])].filter(Boolean).join(' · ')}</span></div>
      <div>{#if st?.signIn}<a class="ui-btn sm primary" href={st.signIn} target="_blank" rel="noopener noreferrer">{t('Sign in to let it in')}</a>{/if}
        <button class="ui-btn sm" onclick={() => open(x)}>{t('Edit')}</button>
        <ConfirmButton label={t('Take out')} confirm={t('The others no longer reach {name} through the tailnet', { name: name(x.server) })} failure={t('Not done')} run={async () => void track(await connections.leaveTailnet(x.server, typeof s === 'string'), { success: t('The server is out of the tailnet'), onSuccess: () => void reload(), onFailure: () => void reload() })} /></div></div>
    {#if st?.state === 'NeedsMachineAuth'}<p class="hint">{t('An administrator of the tailnet has to approve this server.')}</p>{/if}
    {#if x.routes.length || x.exit}<p class="small">{t('Offers')}: <span class="mono">{[...x.routes, ...(x.exit ? [t('all traffic')] : [])].join(', ')}</span></p>{/if}
    {#if st?.waiting.length}<p class="hint">{t('{nets} waits for approval in the tailnet’s settings', { nets: st.waiting.join(', ') })}</p>{/if}
    {#each st?.health ?? [] as h (h)}<p class="hint">{h}</p>{/each}
    {#if st?.peers.length}<details><summary>{t('Devices ({n})', { n: st.peers.length })}</summary><div style="overflow-x: auto"><table class="t"><tbody>
      {#each st.peers as p (p.name + p.addresses[0])}<tr><td><strong>{p.name}</strong> <span class="small muted">{p.os}</span></td><td class="mono small">{[p.addresses[0], ...p.networks].filter(Boolean).join(', ')}</td>
        <td>{#if p.online}<span class="pill">{t('online')}</span>{:else}<span class="pill off">{t('offline')}</span>{#if p.seen}<br /><span class="small muted">{new Date(p.seen).toLocaleString()}</span>{/if}{/if}</td>
        <td class="small muted">{#if p.receivedBytes || p.sentBytes}↓ {formatBytes(p.receivedBytes)} · ↑ {formatBytes(p.sentBytes)}{#if p.online}<br />{p.direct ? t('direct') : t('through a relay')}{/if}{/if}</td></tr>{/each}
    </tbody></table></div></details>{/if}
  </div>{/each}
{:else}<div class="ui-panel card"><p>{t('No server is in a tailnet yet.')}</p><p class="muted">{t('You need an account of Tailscale, or your own Headscale. VirtoMir installs the rest.')}</p></div>{/if}

<Dialog open={!!form} title={form?.known ? name(form.server) : t('Let a server into the tailnet')} onclose={() => (form = null)}>
  {#if form}<div class="deck-form">
    {#if !form.known}
      <label class="ui-field"><span class="label">{t('Server')}</span><select class="ui-input" value={form.server} onchange={(e) => { form!.server = e.currentTarget.value; form!.routes = []; void look(form!.server) }}>{#each free as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select></label>
      <label class="ui-field"><span class="label">{t('Whose tailnet')}</span><select class="ui-input" value={form.own ? 'own' : ''} onchange={(e) => (form!.own = e.currentTarget.value === 'own')}><option value="">Tailscale</option><option value="own">{t('A Headscale of your own')}</option></select></label>
      {#if form.own}<label class="ui-field"><span class="label">{t('Address of your Headscale')}</span><input class="ui-input mono" bind:value={form.control} placeholder="https://headscale.example.com" /></label>{/if}
      <label class="ui-field"><span class="label">{t('Auth key, if you have one')}</span><input class="ui-input mono" type="password" autocomplete="off" bind:value={form.key} /></label>
      <p class="hint">{t('Without a key you get a link to sign in with. The key is used once and not kept.')}</p>{/if}
    <fieldset class="ui-field"><legend class="label">{t('Networks the others may reach through it')}</legend>
      {#each choices as n (n)}<label class="check"><input type="checkbox" value={n} bind:group={form.routes} /> <span class="mono">{n}</span></label>{/each}
      <input class="ui-input mono" bind:value={form.more} placeholder={t('another network or address')} aria-label={t('another network or address')} /></fieldset>
    <label class="check"><input type="checkbox" bind:checked={form.exit} /> {t('The others may send all their traffic through it (exit node)')}</label>
    <label class="check"><input type="checkbox" bind:checked={form.accept} /> {t('It uses the networks that others offer')}</label>
    {#if form.accept}<p class="hint">{t('Careful: when another device offers the network this server is in, the server can no longer be reached from there.')}</p>{/if}
    {#if lacks}<p class="hint">{lacks}</p>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (form = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!!lacks} onclick={save}>{form?.known ? t('Save') : t('Let in')}</button>{/snippet}
</Dialog>
