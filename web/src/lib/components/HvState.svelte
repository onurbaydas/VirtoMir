<script lang="ts">
  import type { HvMachine } from '../hypervisors'
  import { t } from '../i18n.svelte'
  let { state }: { state: HvMachine['state'] } = $props()
  const TEXT: Record<HvMachine['state'], string> = { running: t('running'), paused: t('paused'), stopped: t('stopped'), starting: t('changing'), failed: t('failed'), unknown: t('unknown') }
</script>

<span class="pill {{ running: '', paused: 'warn', starting: 'warn', failed: 'drop', stopped: 'off', unknown: 'off' }[state]}">{TEXT[state] ?? state}</span>
