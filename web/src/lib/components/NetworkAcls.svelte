<script lang="ts">
  // Rule sets that many machines' firewalls share (#62).
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import type { FirewallRule } from '../enterprise'
  import { plural } from '../format'
  import { live } from '../live.svelte'
  import { t } from '../i18n.svelte'
  import { cleanRules, netx, slugOf, type NetAcl } from '../netextras'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  import FirewallRules from './FirewallRules.svelte'

  let acls = $state<NetAcl[] | null>(null)
  let doms = $derived(live.snapshot?.domains ?? [])
  let error = $state('')
  async function load() {
    try {
      acls = await netx.acls()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => void load())
  const nameOf = (u: string) => doms.find((d) => d.uuid === u)?.name ?? u.slice(0, 8)

  let open = $state(false)
  let id = $state('')
  let name = $state('')
  let description = $state('')
  let rules = $state<FirewallRule[]>([])
  let members = $state<string[]>([])
  let had = $state<string[]>([])
  let busy = $state(false)
  let formErr = $state('')
  let vms = $derived(doms.filter((d) => d.kind !== 'container'))
  function edit(a?: NetAcl) {
    id = a?.id ?? ''
    name = a?.name ?? ''
    description = a?.description ?? ''
    rules = a ? a.rules.map((r) => ({ ...r })) : []
    had = [...(a?.machines ?? [])]
    members = [...had]
    formErr = ''
    open = true
  }
  async function save() {
    busy = true
    formErr = ''
    try {
      const body = { id: id || slugOf(name, (acls ?? []).map((a) => a.id)), name: name.trim(), description: description.trim() || undefined, rules: cleanRules($state.snapshot(rules)) }
      await (id ? netx.saveAcl(body) : netx.createAcl(body))
      id = body.id
      const failed: string[] = []
      for (const u of new Set([...had, ...members])) {
        if (had.includes(u) === members.includes(u)) continue
        try {
          await netx.follow(body.id, u, members.includes(u))
        } catch (e) {
          failed.push(`${nameOf(u)}: ${errorText(e)}`)
        }
      }
      toasts.push({ kind: failed.length ? 'warn' : 'info', title: t('{name} saved', { name: body.name }), detail: failed.join(' · ') || t('In effect on its machines now.') })
      open = false
      await load()
    } catch (e) {
      formErr = errorText(e)
    } finally {
      busy = false
    }
  }
  const toggle = (u: string) => (members = members.includes(u) ? members.filter((x) => x !== u) : [...members, u])
</script>

{#if error}
  <div class="ui-error-box">{error}</div>
{:else if acls}
  <p class="muted">{t('Write the rules once and give them to many machines; a change counts on all of them at once.')}</p>
  {#each acls as a (a.id)}
    <div class="set">
      <div class="what"><strong>{a.name}</strong> <span class="muted">{plural(a.rules.length, 'rule')} · {a.machines.length ? a.machines.map(nameOf).join(', ') : t('no machine yet')}</span>
        {#if a.description}<span class="muted">{a.description}</span>{/if}</div>
      <button class="ui-btn sm" onclick={() => edit(a)}>{session.can('admin') ? t('Edit') : t('Show')}</button>
      <span inert={!session.can('admin')}><ConfirmButton label={t('Delete')} confirm={t('Delete?')} disabled={a.machines.length > 0} title={a.machines.length ? t('Take it off its machines first.') : ''} failure={t('Could not delete {name}', { name: a.name })} run={async () => { await netx.deleteAcl(a.id); await load() }} /></span>
    </div>
  {/each}
  <button class="ui-btn sm" disabled={!session.can('admin')} title={session.why('admin')} onclick={() => edit()}><Plus size={13} /> {t('New rule set')}</button>
{/if}

<Dialog {open} title={id ? name : t('New rule set')} onclose={() => (open = false)} width={860}>
  <div class="form">
    <div class="two">
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={name} placeholder={t('Web servers')} maxlength="80" disabled={!session.can('admin')} /></label>
      <label class="ui-field"><span class="label">{t('Description')}</span><input class="ui-input" bind:value={description} maxlength="300" disabled={!session.can('admin')} /></label>
    </div>
    <FirewallRules bind:rules admin={session.can('admin')} />
    <span class="hint">{t('Rules that block count before rules that allow, whatever set they are in. A machine\'s own rules come first of all; what happens to the rest is set in its firewall.')}</span>
    <fieldset disabled={!session.can('admin')}>
      <legend>{t('Machines that follow it')}</legend>
      {#each vms as d (d.uuid)}<label class="ui-switch"><input type="checkbox" checked={members.includes(d.uuid)} onchange={() => toggle(d.uuid)} /> {d.name}</label>{:else}<p class="muted">{t('No machines on this host.')}</p>{/each}
    </fieldset>
    {#if formErr}<div class="ui-error-box">{formErr}</div>{/if}
  </div>
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (open = false)}>{t('Cancel')}</button>
    <button class="ui-btn primary" disabled={busy || !name.trim() || !rules.length || !session.can('admin')} title={!name.trim() ? t('Give it a name.') : !rules.length ? t('Add a rule.') : ''} onclick={() => void save()}>{busy ? t('Saving…') : t('Save')}</button>
  {/snippet}
</Dialog>

<style>
  .muted { margin: 0; color: var(--text-3); font-size: 13px; }
  .hint { color: var(--text-3); font-size: 12.5px; }
  .set { display: flex; align-items: center; gap: 10px; padding: 8px 0; border-bottom: 1px solid var(--border); margin-bottom: 8px; }
  .what { flex: 1; display: flex; flex-wrap: wrap; gap: 6px; align-items: baseline; font-size: 13.5px; }
  .form { display: flex; flex-direction: column; gap: 14px; }
  .two { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
  fieldset { border: 1px solid var(--border); border-radius: var(--r-md); padding: 10px 14px; display: flex; flex-wrap: wrap; gap: 8px 18px; margin: 0; }
  legend { font-size: 12.5px; color: var(--text-2); padding: 0 6px; }
</style>
