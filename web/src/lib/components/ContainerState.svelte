<script lang="ts">
  import type { Container } from '../containers'
  import { t } from '../i18n.svelte'
  // A container's state in words, with its health check and who else manages it.
  let { c }: { c: Container } = $props()
  const TEXT: Record<Container['state'], string> = {
    created: t('never started'), running: t('running'), paused: t('paused'), restarting: t('restarting'), exited: t('stopped'), dead: t('dead'), unknown: t('unknown'),
  }
  // 137 and 143 are how stopping and force off end a program: not a failure of its own.
  let failed = $derived(c.state === 'exited' && !!c.exitCode && c.exitCode !== 137 && c.exitCode !== 143)
  let cls = $derived(c.state === 'running' ? (c.health === 'unhealthy' ? 'drop' : '') : c.state === 'dead' || failed ? 'drop' : c.state === 'restarting' || c.state === 'paused' ? 'warn' : 'off')
</script>

<span class="pill {cls}">{failed ? t('failed (code {code})', { code: c.exitCode }) : TEXT[c.state]}</span>
{#if c.health === 'unhealthy'}<span class="pill drop">{t('unhealthy')}</span>{:else if c.health === 'starting'}<span class="pill warn">{t('starting up')}</span>{/if}
{#if c.managedBy === 'kubernetes'}<span class="tag" title={t('Changed with kubectl, not here')}>Kubernetes</span>
{:else if c.managedBy === 'ceph'}<span class="tag" title={t('Changed on the Ceph page, not here')}>Ceph</span>
{:else if c.managedBy === 'systemd'}<span class="tag" title={t('A systemd unit starts it and may undo changes made here')}>systemd</span>{/if}
