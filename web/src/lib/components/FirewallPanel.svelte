<script lang="ts">
  import { t } from '../i18n.svelte'
  // A machine's firewall (ADR-0033): a libvirt network filter on the host side of its network
  // adapters, so the guest cannot switch it off. IPv4 and IPv6, stateful (replies are let through).
  import Shield from '@lucide/svelte/icons/shield'
  import Save from '@lucide/svelte/icons/save'
  import { errorText } from '../api'
  import { ent, type Firewall } from '../enterprise'
  import { plural } from '../format'
  import { cleanRules, netx, type NetAcl } from '../netextras'
  import FirewallRules from './FirewallRules.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'

  let { uuid, name, active }: { uuid: string; name: string; active: boolean } = $props()

  let fw = $state<Firewall | null>(null)
  let error = $state('')
  let dirty = $state(false)
  let saving = $state(false)

  async function load() {
    try {
      fw = await ent.firewall(uuid)
      dirty = false
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void uuid
    void load()
  })

  let acls = $state<NetAcl[]>([])
  $effect(() => {
    netx.acls().then((l) => (acls = l)).catch(() => (acls = [])) // older host: none
  })
  function follow(id: string, on: boolean) {
    if (!fw) return
    fw.acls = on ? [...(fw.acls ?? []), id] : (fw.acls ?? []).filter((x) => x !== id)
    dirty = true
  }

  async function save() {
    if (!fw) return
    saving = true
    try {
      const clean = { ...fw, rules: cleanRules(fw.rules) }
      const res = await ent.saveFirewall(uuid, clean)
      toasts.push({
        kind: res.liveError ? 'warn' : 'info',
        title: fw.enabled ? t('Firewall of {name} saved', { name: name }) : t('Firewall of {name} off', { name: name }),
        detail: res.liveError ?? (active ? 'In effect now.' : t('In effect from the next start.')),
      })
      await load()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(e) })
    } finally {
      saving = false
    }
  }
  let admin = $derived(session.can('admin'))
</script>

{#if error}
  <div class="ui-error-box">{error}</div>
{:else if !fw}
  <p class="muted">{t('Reading the firewall…')}</p>
{:else}
  <section class="ui-panel fw">
    <header>
      <h2><Shield size={16} /> {t('Firewall')}</h2>
      <label class="ui-switch"><input type="checkbox" bind:checked={fw.enabled} onchange={() => (dirty = true)} disabled={!admin} /> {fw.enabled ? 'On' : 'Off'}</label>
    </header>
    <p class="muted">{t('Enforced on the host; the first matching rule wins. A rule without an address applies to IPv4 and IPv6.')}</p>
    {#if fw.enabled && !fw.rules.length && !fw.acls?.length && fw.defaultIn === 'accept' && fw.defaultOut === 'accept'}
      <p class="warn">{t('On, but with no rules and both defaults on Allow it blocks nothing.')}</p>
    {:else if fw.enabled && fw.defaultOut === 'drop' && !fw.acls?.length && !fw.rules.some((r) => r.direction === 'out' && r.action === 'accept')}
      <p class="warn">{t('Outgoing is blocked with no exception: the machine gets no DHCP lease, DNS or updates.')}</p>
    {/if}
    {#if fw.adapters?.length === 0}<div class="ui-error-box">{t('This machine has no adapter the firewall can apply to.')}</div>{/if}
    {#if fw.unsupported?.length}<p class="warn">{t('Not covered: {v} (macvtap/direct or passthrough adapters bypass host filters).', { v: fw.unsupported.join(', ') })}</p>{/if}

    {#if fw.enabled}
      <div class="defaults">
        <label class="ui-field"><span class="label">{t('Incoming, when no rule matches')}</span>
          <select class="ui-input" bind:value={fw.defaultIn} onchange={() => (dirty = true)} disabled={!admin}><option value="accept">{t('Allow')}</option><option value="drop">{t('Block')}</option></select></label>
        <label class="ui-field"><span class="label">{t('Outgoing, when no rule matches')}</span>
          <select class="ui-input" bind:value={fw.defaultOut} onchange={() => (dirty = true)} disabled={!admin}><option value="accept">{t('Allow')}</option><option value="drop">{t('Block')}</option></select></label>
        <label class="ui-switch"><input type="checkbox" bind:checked={fw.antiSpoof} onchange={() => (dirty = true)} disabled={!admin} /> {t('Anti-spoofing: only its own MAC and IP (libvirt clean-traffic)')}</label>
      </div>

      <FirewallRules bind:rules={fw.rules} {admin} onchange={() => (dirty = true)} />

      {#if acls.length || fw.acls?.length}
        <div class="sets">
          <h3>{t('Shared rule sets')}</h3>
          <p class="muted">{t('They count after the rules above; what any of them blocks is blocked. Edit them on the Networks page.')}</p>
          {#each acls as a (a.id)}
            <label class="ui-switch" title={a.description}>
              <input type="checkbox" checked={fw.acls?.includes(a.id)} disabled={!admin} onchange={(e) => follow(a.id, e.currentTarget.checked)} />
              {a.name} <span class="muted">{plural(a.rules.length, 'rule')}</span>
            </label>
          {/each}
        </div>
      {/if}
    {/if}
    {#if admin}
      <footer>
        <button class="ui-btn primary" disabled={!dirty || saving} onclick={save}><Save size={14} /> {saving ? 'Saving…' : t('Save firewall')}</button>
        {#if dirty}<button class="ui-btn ghost" onclick={load}>{t('Discard')}</button>{/if}
      </footer>
    {/if}
  </section>
{/if}

<style>
  .fw { padding: 16px; display: flex; flex-direction: column; gap: 12px; }
  header { display: flex; justify-content: space-between; align-items: center; }
  h2 { display: flex; gap: 8px; align-items: center; margin: 0; font-size: 15px; }
  .muted { color: var(--text-2); font-size: 13px; margin: 0; }
  .warn { color: var(--warn); font-size: 13px; margin: 0; }
  .defaults { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 10px; align-items: end; }
  .sets { display: flex; flex-direction: column; gap: 8px; }
  h3 { margin: 0; font-size: 13.5px; }
  footer { display: flex; gap: 6px; flex-wrap: wrap; }
</style>
