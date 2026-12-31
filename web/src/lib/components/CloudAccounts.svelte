<script lang="ts">
  // Picks a public cloud account machines can be copied with, or adds one.
  import { errorText } from '../api'
  import { t } from '../i18n.svelte'
  import { type Cloud, type CloudKind, CLOUD_NAMES, COPY_CLOUDS, imports } from '../imports'
  import CloudForm from './CloudForm.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  /** kind: only accounts of this cloud. */
  let { kind, account = $bindable('') }: { kind?: CloudKind; account?: string } = $props()

  let all = $state<Cloud[] | null>(null)
  let kinds = $derived<CloudKind[]>(kind ? [kind] : COPY_CLOUDS)
  let clouds = $derived((all ?? []).filter((c) => kinds.includes(c.kind)))
  let editing = $state<{ was?: Cloud } | null>(null)
  let busy = $state(false)
  let error = $state('')
  let current = $derived(clouds.find((c) => c.name === account))

  function show(list: Cloud[], want = account) {
    all = list
    account = (clouds.find((c) => c.name === want) ?? clouds[0])?.name ?? ''
    editing = clouds.length ? null : {}
  }
  $effect(() => {
    imports.clouds().then((c) => show(c)).catch((e) => (error = errorText(e)))
  })
  async function forget() {
    busy = true
    error = ''
    try {
      await imports.removeCloud(account)
      show((all ?? []).filter((c) => c.name !== account), '')
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

{#if editing}
  <CloudForm {kinds} was={editing.was} have={all ?? []} copying onsaved={show} oncancel={clouds.length ? () => (editing = null) : undefined} />
{:else if all}
  <div class="row pick">
    <label class="ui-field"><span class="label">{t('Account')}</span>
      <select class="ui-input" bind:value={account}>
        {#each clouds as c (c.name)}<option value={c.name}>{c.name}{kind ? '' : ` · ${CLOUD_NAMES[c.kind]}`}{c.region ? ` · ${c.region}` : ''}</option>{/each}
      </select></label>
    <button type="button" class="ui-btn" disabled={busy} onclick={() => (editing = { was: current })}>{t('Edit')}</button>
    <button type="button" class="ui-btn" disabled={busy} onclick={() => (editing = {})}>{t('Add another')}</button>
    {#if account}<ConfirmButton label={t('Forget')} confirm={t('Forget {name}?', { name: account })} size="md" run={forget} />{/if}
  </div>
{/if}
{#if error}<div class="ui-error-box">{error}</div>{/if}

<style>
  .row {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
  .pick {
    align-items: flex-end;
  }
  .pick .ui-field {
    flex: 1;
    min-width: 200px;
  }
</style>
