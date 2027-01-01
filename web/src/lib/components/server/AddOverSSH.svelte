<script lang="ts">
  // Signs in to a server over SSH once with a password; from then on this host's key does (ADR-0087).
  import { api, ApiError, errorText } from '../../api'
  import { t } from '../../i18n.svelte'
  import { servers, type ServerRow } from '../../servers.svelte'
  import Dialog from '../Dialog.svelte'
  let { vm = '', name: first = '', address: at = '', onclose, onadded }: { vm?: string; name?: string; address?: string; onclose: () => void; onadded: (id: string) => void } = $props()
  // svelte-ignore state_referenced_locally
  let f = $state({ name: first, address: at, user: 'root', password: '', via: '' })
  let ways = $state<ServerRow[]>([])
  $effect(() => {
    if (!vm) servers.list().then((l) => (ways = l.servers.filter((s) => s.way === 'ssh' && s.entry)), () => {})
  })
  // The machine's own address, as its network card shows it.
  $effect(() => {
    if (vm && !at)
      api.domain(vm).then((d) => {
        const all = d.devices.flatMap((x) => x.addresses ?? []).map((a) => a.split('/')[0])
        f.address ||= all.find((a) => !a.includes(':')) ?? all[0] ?? ''
      }, () => {})
  })
  let print = $state('')
  let error = $state('')
  let busy = $state(false)
  async function add() {
    busy = true
    error = ''
    try {
      const r = await servers.add({ ...f, address: f.address.trim(), user: f.user.trim(), fingerprint: print, vm })
      onadded(r.id)
    } catch (e) {
      if (e instanceof ApiError && e.code === 'fingerprint' && !print) print = String(e.body.fingerprint ?? '')
      else {
        error = errorText(e)
        print = ''
      }
    } finally {
      busy = false
    }
  }
</script>

<Dialog open title={vm ? t('Sign in to {name} over SSH', { name: first }) : t('Add a server over SSH')} subtitle={t('Nothing is installed there')} {onclose}>
  <form id="add-ssh" class="deck-form" onsubmit={(e) => (e.preventDefault(), void add())}>
    {#if error}<div class="ui-error-box">{error}</div>{/if}
    {#if print}
      <p>{t('This is the first connection to {name}. Compare this with what the server itself shows; a different one means that something else is answering.', { name: f.address })}</p>
      <code class="mono">{print}</code>
      <span class="hint">{t('On the server:')} <code>ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</code></span>
    {:else}
      <label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input mono" bind:value={f.address} placeholder="192.168.1.20" autocapitalize="off" spellcheck="false" /></label>
      {#if ways.length}<label class="ui-field"><span class="label">{t('Reached through')}</span><select class="ui-input" bind:value={f.via}><option value="">{t('Nothing: straight from this host')}</option>{#each ways as s (s.entry)}<option value={s.entry}>{s.name}</option>{/each}</select></label>{/if}
      {#if !vm}<label class="ui-field"><span class="label">{t('Name (optional)')}</span><input class="ui-input" bind:value={f.name} /></label>{/if}
      <label class="ui-field"><span class="label">{t('User: root, or one who may use sudo')}</span><input class="ui-input" bind:value={f.user} autocomplete="off" /></label>
      <label class="ui-field"><span class="label">{t('Password (empty: this host’s key is there already)')}</span><input class="ui-input" type="password" bind:value={f.password} autocomplete="new-password" /></label>
      <p class="hint">{t('The password is used once to leave this host’s key there. It is kept, encrypted, only when sudo asks for it.')}</p>
    {/if}
  </form>
  {#snippet footer()}<button class="ui-btn" onclick={onclose}>{t('Cancel')}</button><button class="ui-btn primary" form="add-ssh" disabled={!f.address.trim() || busy}>{busy ? t('Connecting…') : print ? t('It is the same: connect') : t('Connect')}</button>{/snippet}
</Dialog>
