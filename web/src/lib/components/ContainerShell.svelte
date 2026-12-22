<script lang="ts">
  // A shell in a container, or the console of another hypervisor's machine: xterm.js over the daemon's WebSocket. Binary messages are what is
  // typed and printed, a text message tells the window's size. It does not reconnect by itself:
  // a new connection is a new shell.
  import RefreshCw from '@lucide/svelte/icons/refresh-cw'
  import type { Terminal as TerminalType } from '@xterm/xterm'
  import { wsURL } from '../api'
  import { t } from '../i18n.svelte'
  import { theme } from '../theme.svelte'

  let { path, console = false }: { path: string; console?: boolean } = $props()

  let el = $state<HTMLDivElement>()
  let conn = $state<'connecting' | 'connected' | 'ended'>('connecting')
  let term: TerminalType | null = null
  let ws: WebSocket | null = null

  function colors() {
    const css = (n: string) => getComputedStyle(document.documentElement).getPropertyValue(n).trim()
    return { background: css('--bg-elev'), foreground: css('--text'), cursor: css('--accent'), selectionBackground: css('--accent-soft') }
  }
  const size = () => ws?.readyState === WebSocket.OPEN && term && ws.send(JSON.stringify({ cols: term.cols, rows: term.rows }))

  function open() {
    if (!term) return
    const old = ws
    conn = 'connecting'
    const sock = new WebSocket(wsURL(path))
    ws = sock
    old?.close()
    sock.binaryType = 'arraybuffer'
    sock.onopen = () => {
      conn = 'connected'
      size()
      term?.focus()
    }
    sock.onmessage = (e) => term?.write(new Uint8Array(e.data as ArrayBuffer))
    sock.onclose = (e) => {
      if (ws !== sock) return
      ws = null
      conn = 'ended'
      if (e.reason) term?.write(`\r\n\x1b[2m[${e.reason}]\x1b[0m\r\n`)
    }
  }

  $effect(() => {
    if (!el) return
    void path
    let ro: ResizeObserver | undefined
    let disposed = false
    void (async () => {
      const [{ Terminal }, { FitAddon }] = await Promise.all([import('@xterm/xterm'), import('@xterm/addon-fit')])
      await import('@xterm/xterm/css/xterm.css')
      if (disposed || !el) return
      term = new Terminal({ fontFamily: getComputedStyle(document.documentElement).getPropertyValue('--font-mono'), fontSize: 13, cursorBlink: true, scrollback: 5000, theme: colors() })
      const fit = new FitAddon()
      term.loadAddon(fit)
      term.open(el)
      fit.fit()
      term.onData((d) => ws?.readyState === WebSocket.OPEN && ws.send(new TextEncoder().encode(d)))
      term.onResize(size)
      ro = new ResizeObserver(() => fit.fit())
      ro.observe(el)
      open()
    })()
    return () => {
      disposed = true
      ro?.disconnect()
      const old = ws
      ws = null
      old?.close()
      term?.dispose()
      term = null
    }
  })
  $effect(() => {
    void theme.resolved
    if (term) term.options.theme = colors()
  })
</script>

<div class="shell">
  <div class="bar">
    <span class="muted small" role="status">{conn === 'connected' ? t('Connected') : conn === 'connecting' ? t('Connecting…') : console ? t('Disconnected') : t('The shell ended.')}</span>
    <button class="ui-btn sm" onclick={() => (term?.reset(), open())}><RefreshCw size={13} /> {console ? t('Reconnect') : t('New shell')}</button>
  </div>
  <div class="term" bind:this={el}></div>
</div>

<style>
  .shell {
    border: var(--frame) solid var(--border-strong);
    background: var(--surface);
  }
  .shell .bar {
    align-items: center;
    padding: 8px 10px;
    margin: 0;
    border-bottom: 1px solid var(--border);
  }
  .term {
    box-sizing: border-box;
    height: 460px;
    overflow: hidden;
    padding: 8px;
    background: var(--bg-elev);
  }
</style>
