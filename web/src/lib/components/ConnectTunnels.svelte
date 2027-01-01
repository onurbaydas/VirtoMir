<script lang="ts">
  // Servers that nobody can call: they call one of ours, and VirtoMir comes back that way.
  import { SvelteMap } from 'svelte/reactivity'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import { connections, type ReverseTunnel } from '../connect'
  import { t } from '../i18n.svelte'
  import type { ServerRow } from '../servers.svelte'
  import { router } from '../router.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  import AddOverSSH from './server/AddOverSSH.svelte'
  let { tunnels, rows, name, reload }: { tunnels: ReverseTunnel[]; rows: ServerRow[]; name: (id: string) => string; reload: () => Promise<void> } = $props()

  const up = new SvelteMap<string, boolean | string>()
  let ids = $derived(tunnels.map((x) => x.id).join(' '))
  $effect(() => {
    const now = ids.split(' ').filter(Boolean)
    const ask = () => !document.hidden && now.forEach((id) => connections.tunnelUp(id).then((r) => up.set(id, r.up), (e) => up.set(id, errorText(e))))
    ask()
    const timer = setInterval(ask, 10000)
    return () => clearInterval(timer)
  })
  let form = $state<{ name: string; relay: string; address: string } | null>(null)
  let script = $state('')
  let busy = $state(false)
  let add = $state<ReverseTunnel | null>(null)
  async function relay(id: string) {
    form!.relay = id
    try {
      const f = await connections.look(id)
      if (form?.relay === id) form.address = f.suggested
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not read'), detail: errorText(e) })
    }
  }
  function open() {
    form = { name: '', relay: rows[0]?.id ?? '', address: '' }
    if (form.relay) void relay(form.relay)
  }
  async function create() {
    busy = true
    try {
      script = (await connections.createTunnel({ name: form!.name.trim(), relay: form!.relay, address: form!.address.trim() })).script
      form = null
      void reload()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
    busy = false
  }
  async function copy() {
    try {
      await navigator.clipboard.writeText(script)
      toasts.push({ kind: 'info', title: t('Copied') })
    } catch {
      toasts.push({ kind: 'error', title: t('The browser does not allow copying here; mark the text instead') })
    }
  }
</script>

<div class="bar"><p class="muted">{t('A server behind NAT calls one that can be reached. Its key can open one port there and do nothing else.')}</p>
  <button class="ui-btn primary" disabled={!rows.length} onclick={open}><Plus size={14} /> {t('Bring in a server behind NAT')}</button></div>
{#if tunnels.length}<div class="ui-panel"><table class="t"><thead><tr><th>{t('Name')}</th><th>{t('Calls')}</th><th>{t('State')}</th><th></th></tr></thead><tbody>
  {#each tunnels as x (x.id)}{@const s = up.get(x.id)}
    <tr><td><strong>{x.name}</strong></td><td>{name(x.relay)}<br /><span class="small muted mono">127.0.0.1:{x.port}</span></td>
      <td>{#if s === true}<span class="pill">{t('connected')}</span>{:else if s === false}<span class="pill off">{t('has not called')}</span>{:else if s}<span class="pill drop" title={s}>{t('no answer')}</span>{/if}</td>
      <td class="right-cell">{#if s === true && x.relay === 'host'}<button class="ui-btn sm" onclick={() => (add = x)}>{t('Manage this server')}</button>{/if}
        <ConfirmButton label={t('Delete')} confirm={t('{name} can no longer be reached this way', { name: x.name })} failure={t('Not done')} run={async () => (await connections.deleteTunnel(x.id), void reload())} /></td></tr>{/each}
</tbody></table></div>
{:else}<div class="ui-panel card"><p>{t('No server calls in yet.')}</p><p class="muted">{t('You get a script to run there once.')}</p></div>{/if}

<Dialog open={!!form} title={t('Bring in a server behind NAT')} onclose={() => (form = null)}>
  {#if form}<div class="deck-form">
    <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={form.name} maxlength="60" placeholder={t('Branch office')} /></label>
    <label class="ui-field"><span class="label">{t('It calls')}</span><select class="ui-input" value={form.relay} onchange={(e) => relay(e.currentTarget.value)}>{#each rows as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select></label>
    {#if form.relay !== 'host'}<p class="hint">{t('Choose this host to manage the server here afterwards; through another one it is reached only from there.')}</p>{/if}
    <label class="ui-field"><span class="label">{t('At this address, as seen from outside')}</span><input class="ui-input mono" bind:value={form.address} /></label>
    {#if !form.name.trim()}<p class="hint">{t('Give it a name')}</p>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (form = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={busy || !form?.name.trim() || !form?.address.trim()} onclick={create}>{busy ? t('Working…') : t('Make the script')}</button>{/snippet}
</Dialog>
<Dialog open={!!script} width={760} title={t('Run this once on the server, as root')} subtitle={t('Shown only now: it holds the key of this tunnel')} onclose={() => (script = '')}>
  <div class="deck"><p>{t('It sets up a service that calls and keeps calling, and lets VirtoMir sign in as root with its key.')}</p><pre class="code" style="max-height: 320px">{script}</pre></div>
  {#snippet footer()}<button class="ui-btn" onclick={copy}>{t('Copy')}</button><button class="ui-btn primary" onclick={() => (script = '')}>{t('Done')}</button>{/snippet}
</Dialog>
{#if add}<AddOverSSH name={add.name} address="127.0.0.1:{add.port}" onclose={() => (add = null)} onadded={(id) => router.navigate(`/servers/${id}`)} />{/if}
