<script lang="ts" generics="T">
  // What a panel shows until its answer is there: loading, or why there is none.
  import type { Snippet } from 'svelte'
  import { t } from '../../i18n.svelte'
  import type { Ask } from '../../servers.svelte'
  let { ask, children, missing }: { ask: Ask<T>; children: Snippet<[T]>; missing?: Snippet } = $props()
</script>

{#if ask.error}
  <div class="ui-error-box">{ask.error} <button class="ui-btn sm ghost" disabled={ask.busy} onclick={ask.load}>{t('Try again')}</button></div>
  {@render missing?.()}
{/if}
{#if ask.data !== null}
  {@render children(ask.data)}
{:else if !ask.error}
  <p class="muted">{t('Loading…')}</p>
{/if}
