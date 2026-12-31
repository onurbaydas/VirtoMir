<script lang="ts">
  import ContainerIcon from '@lucide/svelte/icons/container'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import TextEditor from './TextEditor.svelte'
  import Wait from './Wait.svelte'
  interface Project { name: string; engine: string; file: string; status: string; ours: boolean }
  let { s }: { s: Srv } = $props()
  const all = new Ask(() => s.get<{ projects: Project[]; installed: boolean }>('/projects'))
  const newer = new Ask(async () => list((await s.get<{ images: string[] }>('/projects/newer')).images))
  $effect(() => void all.load())
  let edit = $state<Project | null>(null)
  let f = $state<{ name: string; text: string } | null>(null)
  const SAMPLE = 'services:\n  web:\n    image: docker.io/library/nginx:stable\n    restart: unless-stopped\n    ports:\n      - "8080:80"\n'
  const run = (p: Project, action: string) => s.job('/projects/run', { name: p.name, file: p.file, action }, t('{name}: done', { name: p.name }), () => void all.load())
</script>

<section class="ui-panel card"><div class="card-head"><h3>{t('Containers')}</h3><div class="right"><button class="ui-btn sm" disabled={newer.busy} onclick={newer.load}>{newer.busy ? t('Looking…') : t('Look for newer images')}</button><a class="ui-btn sm primary" href={router.scoped(`/containers?server=${encodeURIComponent(s.id)}`)} onclick={router.link}><ContainerIcon size={13} /> {t('Containers, images and volumes')}</a></div></div>
  {#if newer.error}<div class="ui-error-box">{newer.error}</div>{/if}
  {#if newer.data}<p class="small">{newer.data.length ? t('A newer build is out: {names}', { names: newer.data.join(', ') }) : t('No newer images found')}</p>{/if}</section>
<div class="bar"><h3>{t('Compose projects')}</h3><button class="ui-btn sm primary" disabled={!all.data?.installed} onclick={() => (f = { name: '', text: SAMPLE })}>{t('New project')}</button></div>
<Wait ask={all}>
  {#snippet children(d)}
    {#if !d.installed}<div class="ui-panel card"><p>{t('Docker or Podman with Compose is not installed on this server.')}</p><div class="right"><button class="ui-btn sm" onclick={() => s.job('/software/docker/install', {}, t('Installed'), () => void all.load())}>{t('Install {name}', { name: 'Docker' })}</button><button class="ui-btn sm" onclick={() => s.job('/software/podman/install', {}, t('Installed'), () => void all.load())}>{t('Install {name}', { name: 'Podman' })}</button></div></div>{/if}
    <div class="ui-panel"><table class="t"><tbody>
      {#each list(d.projects) as p (p.engine + p.name)}
        <tr><td><strong>{p.name}</strong> <span class="pill {p.status.includes('running') ? '' : 'off'}">{p.status || t('stopped')}</span><br /><span class="mono small muted">{p.engine} · {p.file}</span></td>
          <td class="right-cell"><button class="ui-btn sm" onclick={() => (edit = p)}>{t('Edit')}</button><button class="ui-btn sm" onclick={() => run(p, 'up')}>{t('Start')}</button><button class="ui-btn sm" onclick={() => run(p, 'update')}>{t('Update')}</button><button class="ui-btn sm" onclick={() => run(p, 'restart')}>{t('Restart')}</button><button class="ui-btn sm" onclick={() => run(p, 'stop')}>{t('Stop')}</button><ConfirmButton label={t('Delete')} confirm={t('Delete its containers, keep the volumes')} run={() => run(p, 'delete')} /></td></tr>
      {:else}<tr><td class="muted">{t('No projects yet')}</td></tr>{/each}
    </tbody></table></div>
  {/snippet}
</Wait>
{#if edit}{@const p = edit}<TextEditor {s} path={p.file} onclose={(saved) => ((edit = null), saved && void run(p, 'up'))} />{/if}
<Dialog open={!!f} title={t('New project')} width={720} onclose={() => (f = null)}>
  {#if f}<div class="deck-form"><label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={f.name} placeholder="website" /></label><textarea class="ui-input mono" rows="16" spellcheck="false" bind:value={f.text} aria-label="compose.yaml"></textarea></div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (f = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!/^[a-z0-9][a-z0-9_-]*$/.test(f?.name ?? '') || !f?.text.trim()} onclick={async () => (await s.change(() => s.post('/projects', f), t('Made'))) && ((f = null), void all.load())}>{t('Create')}</button>{/snippet}
</Dialog>
