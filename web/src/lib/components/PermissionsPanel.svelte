<script lang="ts">
  import { t } from '../i18n.svelte'
  import { errorText } from '../api'
  import { permissions, type Grant, type PermObject, type Relation } from '../permissions'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import RelationPicker from './RelationPicker.svelte'
  import Plus from '@lucide/svelte/icons/plus'
  import Trash from '@lucide/svelte/icons/trash'
  import UserRound from '@lucide/svelte/icons/user-round'
  import UsersRound from '@lucide/svelte/icons/users-round'

  /** Who may do what with one object, beyond the roles. */
  let { object }: { object: PermObject } = $props()

  let grants = $state<Grant[] | null>(null)
  let subjects = $state<{ users: string[]; groups: string[] }>({ users: [], groups: [] })
  let error = $state('')
  let kind = $state<'user' | 'group'>('user')
  let name = $state('')
  let relations = $state<Relation[]>(['can_view'])
  let busy = $state(false)
  let known = $derived(kind === 'user' ? subjects.users : subjects.groups)

  async function load() {
    try {
      grants = await permissions.list(object)
      error = ''
    } catch (e) {
      error = errorText(e)
      grants ??= []
    }
  }
  $effect(() => {
    void object.id
    void load()
  })
  $effect(() => {
    permissions.subjects().then((s) => (subjects = s)).catch(() => {})
  })

  async function save(subject: Grant['subject'], rel: Relation[]) {
    busy = true
    try {
      await permissions.save({ subject, object: { ...object }, relations: rel })
      name = ''
      error = ''
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
      await load()
    }
  }
</script>

<section class="ui-panel box">
  <h2>{t('Permissions')}</h2>
  <p class="muted">{t('Rights on this alone, for people without a role that has them. Viewers, operators and admins keep what their role gives.')}</p>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if grants === null}
    <p class="muted">{t('Loading…')}</p>
  {:else}
    {#each grants as g (g.id)}
      <div class="row">
        <span class="who">{#if g.subject.kind === 'group'}<UsersRound size={14} />{:else}<UserRound size={14} />{/if} {g.subject.name}</span>
        <RelationPicker kind={object.kind} value={g.relations} disabled={busy} onchange={(v) => v.length && void save(g.subject, v)} />
        <ConfirmButton label={t('Remove')} confirm={t('Remove now?')} icon={Trash} run={async () => {
          await permissions.remove(g.id)
          toasts.push({ kind: 'info', title: t('Permission removed') })
          await load()
        }} />
      </div>
    {:else}
      <p class="muted">{t('Nobody has extra rights here.')}</p>
    {/each}
    <form class="row add" onsubmit={(e) => (e.preventDefault(), void save({ kind, name: name.trim() }, relations))}>
      <span class="who">
        <select class="ui-input" bind:value={kind} aria-label={t('User or group')} onchange={() => (name = '')}>
          <option value="user">{t('User')}</option>
          <option value="group">{t('Group')}</option>
        </select>
        <input class="ui-input" bind:value={name} list="perm-subjects" placeholder={known[0] ?? ''} aria-label={t('Name')} required />
        <datalist id="perm-subjects">{#each known as n (n)}<option value={n}></option>{/each}</datalist>
      </span>
      <RelationPicker kind={object.kind} value={relations} onchange={(v) => (relations = v)} />
      <button class="ui-btn sm primary" disabled={busy || !name.trim() || relations.length === 0}><Plus size={14} /> {t('Give')}</button>
    </form>
  {/if}
</section>

<style>
  .box {
    display: flex;
    flex-direction: column;
    gap: 12px;
    padding: 16px;
  }
  h2,
  p {
    margin: 0;
  }
  .row {
    display: grid;
    grid-template-columns: minmax(200px, 1fr) 2fr auto;
    gap: 12px;
    align-items: center;
    padding: 8px 0;
    border-top: 1px solid var(--border);
  }
  .who {
    display: flex;
    align-items: center;
    gap: 8px;
    font-weight: 600;
  }
  .who select {
    width: auto;
  }
  @media (max-width: 800px) {
    .row {
      grid-template-columns: 1fr;
    }
  }
</style>
