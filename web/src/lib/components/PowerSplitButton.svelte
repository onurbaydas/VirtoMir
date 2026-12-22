<script lang="ts">
  import { t } from '../i18n.svelte'
  import { onMount } from 'svelte'
  import Play from '@lucide/svelte/icons/play'
  import Power from '@lucide/svelte/icons/power'
  import RotateCw from '@lucide/svelte/icons/rotate-cw'
  import Pause from '@lucide/svelte/icons/pause'
  import Zap from '@lucide/svelte/icons/zap'
  import ChevronDown from '@lucide/svelte/icons/chevron-down'
  import HardDriveDownload from '@lucide/svelte/icons/hard-drive-download'
  import type { Domain } from '../api'
  import { isActive, live } from '../live.svelte'
  import { session } from '../session.svelte'

  interface Props {
    d: Domain
    size?: 'md' | 'lg'
  }
  let { d, size = 'lg' }: Props = $props()

  let open = $state(false)
  let menuRef = $state<HTMLDivElement>()
  // The dropdown lives on <body> with a fixed position so cards further down the page cannot cover it.
  let dropRef = $state<HTMLDivElement>()
  let pos = $state('')

  function portal(node: HTMLElement) {
    document.body.appendChild(node)
    return { destroy: () => node.remove() }
  }
  // Force off and hard reset lose unsaved guest data: the first click arms the item, a
  // second click within a few seconds does it (P1: no name typing for these).
  let armed = $state<'force-off' | 'hard-reset' | null>(null)
  let armTimer: ReturnType<typeof setTimeout> | undefined

  let active = $derived(isActive(d.state))
  let paused = $derived(d.state === 'paused')
  let pending = $derived(live.pending[d.uuid])

  function toggleMenu(e: MouseEvent) {
    e.stopPropagation()
    if (!open && menuRef) {
      const r = menuRef.getBoundingClientRect()
      const right = `right: ${Math.max(8, window.innerWidth - r.right)}px;`
      const up = window.innerHeight - r.bottom < 380
      pos = up ? `${right} bottom: ${window.innerHeight - r.top + 4}px;` : `${right} top: ${r.bottom + 4}px;`
    }
    open = !open
  }

  function closeMenu() {
    open = false
    armed = null
    clearTimeout(armTimer)
  }

  onMount(() => {
    function onDocClick(e: MouseEvent) {
      const t = e.target as Node
      if (menuRef && !menuRef.contains(t) && !dropRef?.contains(t)) closeMenu()
    }
    // A fixed dropdown would drift away from its button on scroll or resize; close it instead.
    function onMove() {
      if (open) closeMenu()
    }
    window.addEventListener('click', onDocClick)
    window.addEventListener('scroll', onMove, true)
    window.addEventListener('resize', onMove)
    return () => {
      window.removeEventListener('click', onDocClick)
      window.removeEventListener('scroll', onMove, true)
      window.removeEventListener('resize', onMove)
      clearTimeout(armTimer)
    }
  })

  function handlePrimary() {
    closeMenu()
    if (!session.may(d.uuid, 'can_operate')) return
    if (active) {
      live.act(d, 'shutdown')
    } else if (paused) {
      live.act(d, 'resume')
    } else {
      live.act(d, 'start')
    }
  }

  function handleAction(act: 'shutdown' | 'reboot' | 'pause' | 'force-off' | 'hard-reset' | 'hibernate') {
    if (!session.may(d.uuid, 'can_operate')) return
    if ((act === 'force-off' || act === 'hard-reset') && armed !== act) {
      armed = act
      clearTimeout(armTimer)
      armTimer = setTimeout(() => (armed = null), 4000)
      return
    }
    closeMenu()
    live.act(d, act === 'hibernate' ? 'save' : act === 'hard-reset' ? 'reset' : act)
  }
</script>

<div class="power-split-wrap {size}" bind:this={menuRef}>
  <div class="button-group">
    <!-- Main Power Action -->
    <button
      class="main-act-btn"
      class:accent={!active}
      class:running={active}
      disabled={!!pending || !session.may(d.uuid, 'can_operate')}
      title={session.may(d.uuid, 'can_operate') ? '' : session.why('operator')}
      onclick={handlePrimary}
    >
      {#if active}
        <Power size={size === 'lg' ? 15 : 13} />
        <span>{t('Shut down')}</span>
      {:else if paused}
        <Play size={size === 'lg' ? 15 : 13} />
        <span>{t('Resume')}</span>
      {:else}
        <Play size={size === 'lg' ? 15 : 13} />
        <span>{t('Start')}</span>
      {/if}
    </button>

    <!-- Split Chevron Trigger -->
    <button
      class="split-chev-btn"
      class:accent={!active}
      class:running={active}
      class:menu-open={open}
      disabled={!!pending || !session.may(d.uuid, 'can_operate')}
      title={t('Advanced Power Control Options')}
      onclick={toggleMenu}
      aria-label={t('Power menu options')}
    >
      <ChevronDown size={14} />
    </button>
  </div>

  <!-- Neo-Brutalist Dropdown Menu -->
  {#if open}
    <div class="power-dropdown" style={pos} bind:this={dropRef} use:portal>
      <div class="dropdown-header">
        <span>{t('Power')}</span>
      </div>

      {#if active}
        <button class="menu-item" onclick={() => handleAction('shutdown')}>
          <Power size={13} />
          <div class="item-text">
            <strong>{t('Shut down')}</strong>
            <span class="sub">{t('Graceful in-guest OS signal')}</span>
          </div>
        </button>

        <button class="menu-item" onclick={() => handleAction('reboot')}>
          <RotateCw size={13} />
          <div class="item-text">
            <strong>{t('Reboot')}</strong>
            <span class="sub">{t('Standard OS restart')}</span>
          </div>
        </button>

        <button class="menu-item" onclick={() => handleAction('pause')}>
          <Pause size={13} />
          <div class="item-text">
            <strong>{t('Pause')}</strong>
            <span class="sub">{t('Freeze the vCPUs; memory stays in use')}</span>
          </div>
        </button>

        <button class="menu-item" onclick={() => handleAction('hibernate')}>
          <HardDriveDownload size={13} />
          <div class="item-text">
            <strong>{t('Save to disk')}</strong>
            <span class="sub">{t('Write memory to disk and stop; next start resumes')}</span>
          </div>
        </button>

        <div class="menu-divider"></div>

        <button class="menu-item warn-item" class:armed={armed === 'hard-reset'} onclick={() => handleAction('hard-reset')}>
          <RotateCw size={13} />
          <div class="item-text">
            <strong>{armed === 'hard-reset' ? t('Click again to reset {name}', { name: d.name }) : t('Hard reset')}</strong>
            <span class="sub">{t('Like the reset button: no shutdown')}</span>
          </div>
        </button>

        <button class="menu-item danger-item" class:armed={armed === 'force-off'} onclick={() => handleAction('force-off')}>
          <Zap size={13} />
          <div class="item-text">
            <strong>{armed === 'force-off' ? t('Click again to force off {name}', { name: d.name }) : t('Force off')}</strong>
            <span class="sub">{t('Like pulling the plug: unsaved data is lost')}</span>
          </div>
        </button>
      {:else}
        <button class="menu-item" onclick={handlePrimary}>
          <Play size={13} />
          <div class="item-text">
            <strong>{paused ? t('Resume') : t('Start')}</strong>
            <span class="sub">{paused ? t('Continue where it was frozen') : t('Boot (or resume a machine saved to disk)')}</span>
          </div>
        </button>
        {#if paused}
          <div class="menu-divider"></div>
          <button class="menu-item danger-item" class:armed={armed === 'force-off'} onclick={() => handleAction('force-off')}>
            <Zap size={13} />
            <div class="item-text">
              <strong>{armed === 'force-off' ? t('Click again to force off {name}', { name: d.name }) : t('Force off')}</strong>
              <span class="sub">{t('Like pulling the plug: unsaved data is lost')}</span>
            </div>
          </button>
        {/if}
      {/if}
    </div>
  {/if}
</div>

<style>
  .power-split-wrap {
    position: relative;
    display: inline-flex;
  }
  .button-group {
    display: inline-flex;
    border: 1px solid var(--border-strong);
    box-shadow: 2px 2px 0 var(--ink);
  }
  .main-act-btn {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    height: 34px;
    padding: 0 14px;
    border: none;
    border-right: 1px solid var(--border-strong);
    background: var(--metal);
    color: var(--text);
    font-family: var(--font-display);
    font-size: 12.5px;
    font-weight: 700;
    cursor: pointer;
  }
  .lg .main-act-btn {
    height: 38px;
    padding: 0 16px;
    font-size: 13px;
  }
  .main-act-btn.accent {
    background: var(--metal-accent);
    color: var(--accent-contrast);
  }
  .main-act-btn.running {
    background: var(--surface);
    color: var(--text);
  }
  .split-chev-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 30px;
    height: 34px;
    border: none;
    background: var(--metal);
    color: var(--text);
    cursor: pointer;
  }
  .lg .split-chev-btn {
    width: 32px;
    height: 38px;
  }
  .split-chev-btn.accent {
    background: var(--metal-accent);
    color: var(--accent-contrast);
    border-left: 1px solid rgba(0, 0, 0, 0.2);
  }
  .main-act-btn:hover:not(:disabled),
  .split-chev-btn:hover:not(:disabled) {
    background: var(--metal-hover);
    color: var(--text);
  }
  .main-act-btn.accent:hover:not(:disabled),
  .split-chev-btn.accent:hover:not(:disabled) {
    background: var(--accent-strong);
  }
  .main-act-btn:disabled,
  .split-chev-btn:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  /* Dropdown Menu */
  .power-dropdown {
    position: fixed;
    min-width: 280px;
    background: var(--bg);
    border: 1px solid var(--border-strong);
    box-shadow: 3px 3px 0 var(--ink);
    z-index: 1000;
    padding: 4px;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .dropdown-header {
    padding: 6px 10px;
    font-size: 10px;
    font-weight: 700;
    color: var(--text-3);
    border-bottom: 1px solid var(--border);
  }
  .menu-item {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    padding: 8px 10px;
    background: transparent;
    border: 1px solid transparent;
    color: var(--text);
    text-align: left;
    cursor: pointer;
    font-family: inherit;
  }
  .menu-item:hover {
    background: var(--surface);
    border-color: var(--border);
  }
  .item-text {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .item-text strong {
    font-size: 11.5px;
    font-weight: 700;
  }
  .item-text .sub {
    font-size: 10px;
    color: var(--text-3);
  }
  .menu-divider {
    height: 1px;
    background: var(--border);
    margin: 3px 0;
  }
  .warn-item:hover {
    background: color-mix(in srgb, var(--warn) 12%, var(--bg));
    border-color: var(--warn);
    color: var(--warn);
  }
  .danger-item:hover {
    background: color-mix(in srgb, var(--danger) 15%, var(--bg));
    border-color: var(--danger);
    color: var(--danger);
  }
  .danger-item:hover .sub,
  .warn-item:hover .sub {
    color: var(--text-2);
  }
  .menu-item.armed {
    background: var(--danger);
    border-color: var(--ink);
    color: #fff;
  }
  .menu-item.armed .sub {
    color: #fff;
  }
</style>
