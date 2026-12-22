<script lang="ts">
  // The rules of a firewall, a machine's own or a shared set's.
  import Plus from '@lucide/svelte/icons/plus'
  import Trash from '@lucide/svelte/icons/trash'
  import ArrowUp from '@lucide/svelte/icons/arrow-up'
  import ArrowDown from '@lucide/svelte/icons/arrow-down'
  import type { FirewallRule } from '../enterprise'
  import { t } from '../i18n.svelte'

  let { rules = $bindable(), admin, onchange }: { rules: FirewallRule[]; admin: boolean; onchange?: () => void } = $props()

  const PRESETS: { label: string; rule: FirewallRule }[] = [
    { label: t('SSH (22)'), rule: { direction: 'in', action: 'accept', protocol: 'tcp', ports: '22' } },
    { label: t('Web (80, 443)'), rule: { direction: 'in', action: 'accept', protocol: 'tcp', ports: '80' } },
    { label: t('RDP (3389)'), rule: { direction: 'in', action: 'accept', protocol: 'tcp', ports: '3389' } },
    { label: t('Ping'), rule: { direction: 'in', action: 'accept', protocol: 'icmp' } },
  ]

  function add(r?: FirewallRule) {
    rules.push(r ? { ...r } : { direction: 'in', action: 'accept', protocol: 'tcp', ports: '', remote: '', comment: '' })
    if (r?.ports === '80') rules.push({ ...r, ports: '443' })
    onchange?.()
  }
  function move(i: number, d: number) {
    const j = i + d
    if (j < 0 || j >= rules.length) return
    ;[rules[i], rules[j]] = [rules[j], rules[i]]
    onchange?.()
  }
  function del(i: number) {
    rules.splice(i, 1)
    onchange?.()
  }
</script>

<table class="t">
  <thead><tr><th></th><th>{t('Direction')}</th><th>{t('Action')}</th><th>{t('Protocol')}</th><th>{t('Port(s)')}</th><th>{t('Remote address')}</th><th>{t('Comment')}</th><th></th></tr></thead>
  <tbody>
    {#each rules as r, i (i)}
      <tr>
        <td class="mono muted">{i + 1}</td>
        <td><select class="ui-input" bind:value={r.direction} onchange={() => onchange?.()} disabled={!admin}><option value="in">{t('In')}</option><option value="out">{t('Out')}</option></select></td>
        <td><select class="ui-input act {r.action}" bind:value={r.action} onchange={() => onchange?.()} disabled={!admin}><option value="accept">{t('Allow')}</option><option value="drop">{t('Drop')}</option><option value="reject">{t('Reject')}</option></select></td>
        <td><select class="ui-input" bind:value={r.protocol} onchange={() => onchange?.()} disabled={!admin}><option value="tcp">{t('TCP')}</option><option value="udp">{t('UDP')}</option><option value="icmp">{t('ICMP')}</option><option value="all">{t('Any')}</option></select></td>
        <td><input class="ui-input mono" placeholder={r.protocol === 'tcp' || r.protocol === 'udp' ? 'any' : '—'} disabled={!admin || (r.protocol !== 'tcp' && r.protocol !== 'udp')} bind:value={r.ports} oninput={() => onchange?.()} /></td>
        <td><input class="ui-input mono" placeholder={t('anyone (or 10.0.0.0/8, 2001:db8::/32)')} bind:value={r.remote} oninput={() => onchange?.()} disabled={!admin} /></td>
        <td><input class="ui-input" bind:value={r.comment} oninput={() => onchange?.()} disabled={!admin} /></td>
        <td class="row-acts">{#if admin}
          <button class="ui-btn sm ghost" title={t('Up')} onclick={() => move(i, -1)}><ArrowUp size={12} /></button>
          <button class="ui-btn sm ghost" title={t('Down')} onclick={() => move(i, 1)}><ArrowDown size={12} /></button>
          <button class="ui-btn sm ghost" title={t('Remove')} onclick={() => del(i)}><Trash size={12} /></button>
        {/if}</td>
      </tr>
    {:else}
      <tr><td colspan="8" class="muted">{t('No rules: only the defaults above apply.')}</td></tr>
    {/each}
  </tbody>
</table>
{#if admin}
  <div class="adds">
    <button class="ui-btn sm" onclick={() => add()}><Plus size={13} /> {t('Rule')}</button>
    {#each PRESETS as p (p.label)}<button class="ui-btn sm ghost" onclick={() => add(p.rule)}>+ {p.label}</button>{/each}
  </div>
{/if}

<style>
  .muted { color: var(--text-2); font-size: 13px; margin: 0; }
  .t { width: 100%; border-collapse: collapse; font-size: 13px; }
  .t th { text-align: left; font: 500 12px var(--font-sans); color: var(--text-2); padding: 6px; border-bottom: 1px solid var(--border); }
  .t td { padding: 4px 6px; border-bottom: 1px solid var(--border); }
  .t .ui-input { min-width: 70px; }
  .act.accept { color: var(--ok); }
  .act.drop, .act.reject { color: var(--danger); }
  .row-acts { white-space: nowrap; }
  .adds { display: flex; gap: 6px; flex-wrap: wrap; }
  @media (max-width: 900px) { .t { display: block; overflow-x: auto; } }
</style>
