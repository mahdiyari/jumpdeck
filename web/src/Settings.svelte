<script lang="ts" module>
  // Survives closing the dialog, so Settings reopens where you left it.
  let lastSection = 'appearance'
</script>

<script lang="ts">
  import { onMount, tick } from 'svelte'
  import { viewport } from './viewport.svelte'
  import Modal from './Modal.svelte'
  import Backup from './Backup.svelte'
  import CredentialForm from './CredentialForm.svelte'
  import { ui, api, askOk, fail, toast, prefs, defaultPrefs, systemFont, themes, termTheme, type Credential, type TermPrefs } from './state.svelte'
  import { chime, copyText, fontStack } from './util'
  import { wallpaper, setWallpaper, removeWallpaper } from './wallpaper.svelte'
  import { notify } from './notify'
  import { browserName, HTTPS_GUIDE } from './util'
  import { checkUpdate, goBack, installUpdate, update } from './update.svelte'
  import { fonts, selectedFont, terminalFont } from './fonts.svelte'
  import { actions, hint, rebind, shortcutGroups, type Action } from './term/shortcuts'
  import Icon, { type IconName } from './Icon.svelte'

  type Known = { host: string; port: number; keyType: string; fingerprint: string; firstSeen: number }
  type ThemeKey = TermPrefs['theme']

  let { onclose, start }: { onclose: () => void; start?: string } = $props()

  const sections: { id: string; label: string; icon: IconName }[] = [
    { id: 'appearance', label: 'Appearance', icon: 'palette' },
    { id: 'terminal', label: 'Terminal', icon: 'terminal' },
    { id: 'shortcuts', label: 'Shortcuts', icon: 'command' },
    { id: 'security', label: 'Security', icon: 'shield' },
    { id: 'credentials', label: 'Credentials', icon: 'key-round' },
    { id: 'known', label: 'Known hosts', icon: 'fingerprint' },
    { id: 'backup', label: 'Backup & restore', icon: 'download' },
    { id: 'updates', label: 'Updates', icon: 'refresh-cw' },
  ]
  // svelte-ignore state_referenced_locally
  let section = $state(start ?? lastSection)
  // svelte-ignore state_referenced_locally
  let opened = $state(!viewport.mobile || !!start)
  const index = $derived(viewport.mobile && !opened)
  let settings: HTMLDivElement
  let backupBusy = $state(false)
  let updateBusy = $state('') // what it is doing
  let back = $state<{ data: 'keep' | 'old'; password: string } | null>(null) // the open form
  const busy = $derived(backupBusy || !!updateBusy)
  $effect(() => void (lastSection = section))

  async function navigate(id?: string) {
    if (id) section = id
    opened = !!id
    if (!viewport.mobile) return
    await tick()
    settings.querySelector<HTMLButtonElement>(id ? '.back' : `nav button[value="${section}"]`)?.focus()
  }

  let totp = $state(ui.totp)
  let creds = $state<Credential[]>([])
  let known = $state<Known[]>([])
  let knownFilter = $state('')
  let pw = $state({ old: '', new: '', confirm: '' })
  let totpSetup = $state<{ secret: string; uri: string } | null>(null)
  let totpCode = $state('')
  let totpPw = $state('')
  let logins = $state<{ id: string; userAgent: string; ip: string; used: number; current: boolean }[]>([])
  let cf = $state<{ cred?: Credential } | null>(null) // the credential form: editing cred, else adding
  let notifyPerm = $state(typeof Notification === 'undefined' ? 'denied' : Notification.permission)
  let recording = $state<Action | null>(null)
  let keyError = $state('')

  function capture(e: KeyboardEvent, action: Action) {
    if (recording !== action || e.key === 'Tab') return
    e.preventDefault()
    e.stopPropagation()
    if (e.repeat || e.isComposing || ['Control', 'Shift', 'Alt', 'Meta', 'AltGraph'].includes(e.key)) return
    keyError = e.key === 'Escape' ? '' : rebind(action, e)
    if (!keyError) recording = null
  }

  const themeNames: Record<ThemeKey, string> = { auto: 'Auto (follows the UI)', jumpdeck: 'Jumpdeck', dracula: 'Dracula', solarizedDark: 'Solarized Dark', light: 'Light' }
  const themeKeys = ['auto', ...Object.keys(themes)] as ThemeKey[]
  // xterm's built-in ANSI colors, for themes that only set background/foreground.
  const ansi = { red: '#cd3131', green: '#0dbc79', yellow: '#e5e510', blue: '#2472c8', magenta: '#bc3fbc', cyan: '#11a8cd' }
  const palette = (k: ThemeKey) => ({ ...ansi, ...termTheme(k) })

  const isCustom = () => prefs.fontFamily !== systemFont && !selectedFont(prefs.fontFamily)
  let picker = $state<HTMLInputElement>()!
  let customFont = $state(isCustom())
  const p = $derived(palette(prefs.theme))
  const filteredKnown = $derived(known.filter((k) => `${k.host}:${k.port} ${k.keyType} ${k.fingerprint}`.toLowerCase().includes(knownFilter.toLowerCase())))

  // Number inputs apply on change (not per keystroke) and clamp, so half-typed values never reach the terminals.
  function num(input: HTMLInputElement, min: number, max: number, def: number) {
    const v = input.valueAsNumber
    return (input.valueAsNumber = Number.isFinite(v) ? Math.min(max, Math.max(min, Math.round(v))) : def)
  }

  function pickFont(v: string) {
    customFont = v === ''
    if (!customFont) prefs.fontFamily = v
  }

  async function setNotify(on: boolean, key: 'notifyLongCommands' | 'hostAlerts' = 'notifyLongCommands') {
    prefs[key] = on
    if (on && typeof Notification !== 'undefined' && Notification.permission === 'default') notifyPerm = await Notification.requestPermission()
  }

  async function testNotify() {
    if (notifyPerm === 'default') notifyPerm = await Notification.requestPermission()
    notify('Jumpdeck', 'Test notification: long commands will look like this.')
  }

  function reset(keys: (keyof TermPrefs)[]) {
    for (const k of keys) (prefs as Record<string, unknown>)[k] = defaultPrefs[k]
    customFont = isCustom()
  }

  const loadCreds = () => api<Credential[]>('GET', '/api/credentials').then((r) => (creds = r), fail)
  const loadKnown = () => api<Known[]>('GET', '/api/known_hosts').then((r) => (known = r), fail)
  const loadLogins = () => api<typeof logins>('GET', '/api/auth/logins').then((r) => (logins = r), fail)

  onMount(() => {
    api<{ totp: boolean }>('GET', '/api/auth/state').then((s) => (totp = ui.totp = s.totp), fail)
    loadCreds()
    loadKnown()
    loadLogins()
  })

  async function signOut(title: string, path: string) {
    if (!await askOk(title, 'Terminals open there disconnect. Agent and tmux sessions keep running.', 'Sign out', true)) return
    await api('DELETE', path).then(() => toast('Signed out'), fail)
    loadLogins()
  }

  async function changePassword(e: SubmitEvent) {
    e.preventDefault()
    if (pw.new !== pw.confirm) return fail(new Error('New passwords do not match'))
    try {
      await api('POST', '/api/auth/password', { old: pw.old, new: pw.new })
      ui.view = 'main' // a request with the old cookie may have opened the login meanwhile
      pw = { old: '', new: '', confirm: '' }
      toast('Password changed')
      loadLogins()
    } catch (e) {
      fail(e)
    }
  }

  async function startTotp() {
    try {
      totpSetup = await api('POST', '/api/auth/totp/setup')
    } catch (e) {
      fail(e)
    }
  }

  async function enableTotp(e: SubmitEvent) {
    e.preventDefault()
    try {
      await api('POST', '/api/auth/totp/enable', { code: totpCode, password: totpPw })
      totp = ui.totp = true
      totpSetup = null
      totpCode = totpPw = ''
      toast('Two-factor authentication enabled')
    } catch (e) {
      fail(e)
    }
  }

  async function disableTotp(e: SubmitEvent) {
    e.preventDefault()
    try {
      await api('POST', '/api/auth/totp/disable', { password: totpPw })
      totp = ui.totp = false
      totpPw = ''
      toast('Two-factor authentication disabled')
    } catch (e) {
      fail(e)
    }
  }

  async function runUpdate(step: string, fn: () => Promise<unknown>) {
    updateBusy = step
    await fn().catch(fail)
    updateBusy = ''
  }

  async function setUpdateChecks(on: boolean) {
    await api('PUT', '/api/update', { off: !on }).catch(fail)
    await checkUpdate().catch(fail)
  }

  async function delCred(c: Credential) {
    if (!await askOk('Delete credential?', c.name, 'Delete', true)) return
    await api('DELETE', `/api/credentials/${c.id}`).catch(fail)
    loadCreds()
  }

  async function delKnown(k: Known) {
    if (!await askOk(`Forget the host key of ${k.host}:${k.port}?`, 'The next connection will ask you to trust it again.', 'Forget', true)) return
    await api('DELETE', `/api/known_hosts?host=${encodeURIComponent(k.host)}&port=${k.port}`).catch(fail)
    loadKnown()
  }
</script>

{#snippet segmented(name: string, value: string, options: [string, string][], set: (v: string) => void)}
  <div class="seg" role="radiogroup" aria-label={name}>
    {#each options as [v, label] (v)}
      <label class:on={value === v}><input type="radio" {name} value={v} checked={value === v} onchange={() => set(v)} />{label}</label>
    {/each}
  </div>
{/snippet}

{#snippet toggle(checked: boolean, label: string, set: (on: boolean) => void)}
  <label class="toggle">
    <input type="checkbox" role="switch" class="switch" aria-label={label} {checked} onchange={(e) => set(e.currentTarget.checked)} />
  </label>
{/snippet}

<Modal title="Settings" {onclose} full locked={busy} onback={viewport.mobile && opened ? () => navigate() : undefined}>
  <div class="settings" class:pages={viewport.mobile} bind:this={settings}>
    {#if !viewport.mobile || index}
      <nav aria-label="Settings sections">
        {#each sections as s (s.id)}
          <button value={s.id} class:on={!index && section === s.id} disabled={busy} aria-current={!index && section === s.id ? 'page' : undefined} onclick={() => navigate(s.id)}>
            <Icon name={s.icon} />{s.label}
          </button>
        {/each}
      </nav>
    {/if}

    {#if !index}
    <div class="content">
      {#if viewport.mobile}
        <button class="back" disabled={busy} onclick={() => navigate()}>← Back to settings</button>
      {/if}
      {#if section === 'appearance'}
        <div class="head"><h3>Appearance</h3><p class="muted">How Jumpdeck and its terminals look. Changes apply right away and are saved in this browser.</p></div>

        <div class="box">
          <div class="item">
            <div class="text"><strong>Interface</strong><span class="muted">System follows your operating system's light or dark mode.</span></div>
            <div class="ctl">
              {@render segmented('ui-theme', prefs.uiTheme, [['system', 'System'], ['dark', 'Dark'], ['light', 'Light']], (v) => (prefs.uiTheme = v as TermPrefs['uiTheme']))}
            </div>
          </div>
        </div>

        <h4>Wallpaper</h4>
        <div class="box">
          <div class="item">
            <div class="text"><strong>Image</strong><span class="muted">Shown behind see-through panes. Kept in this browser only, not in backups. Easiest to read with a dark image on a dark theme, or a light one on a light theme.</span></div>
            <div class="ctl">
              {#if wallpaper.url}<button onclick={() => removeWallpaper().catch(fail)}>Remove</button>{/if}
              <button onclick={() => picker.click()}>{wallpaper.url ? 'Change…' : 'Choose image…'}</button>
              <input type="file" accept="image/*" hidden bind:this={picker} onchange={() => {
                const f = picker.files?.[0]
                picker.value = ''
                if (f) setWallpaper(f).catch(fail)
              }} />
            </div>
          </div>
          {#if wallpaper.url}
            <div class="item">
              <div class="text"><strong>Pane opacity</strong><span class="muted">Lower shows more of the image.</span></div>
              <div class="ctl">
                <input type="range" min="60" max="100" aria-label="Pane opacity" bind:value={prefs.paneOpacity} />
                <span class="val">{prefs.paneOpacity}%</span>
              </div>
            </div>
            <div class="item">
              <div class="text"><strong>Blur</strong></div>
              <div class="ctl">
                <input type="range" min="0" max="40" aria-label="Wallpaper blur" bind:value={prefs.wallpaperBlur} />
                <span class="val">{prefs.wallpaperBlur}px</span>
              </div>
            </div>
          {/if}
        </div>

        <h4>Terminal</h4>

        <div
          class="preview"
          style:background={p.background}
          style:color={p.foreground}
          style:font-family={fontStack(terminalFont.family)}
          style:font-size="{prefs.fontSize}px"
          style:font-weight={prefs.fontWeight}
          style:letter-spacing="{prefs.letterSpacing}px"
          style:line-height={prefs.lineHeight * 1.2}
          aria-hidden="true"
        >
          <div><span style:color={p.green}>dev@box</span>:<span style:color={p.blue}>~/jumpdeck</span>$ git status --short</div>
          <div><span style:color={p.red}> M</span> web/src/Settings.svelte</div>
          <div><span style:color={p.green}>A </span> web/src/term/predict.ts</div>
          <div><span style:color={p.green}>dev@box</span>:<span style:color={p.blue}>~/jumpdeck</span>$ eza --icons</div>
          <div><span style:color={p.blue}>{'\uf07b'} cmd</span>  <span style:color={p.blue}>{'\uf07b'} internal</span>  <span style:color={p.yellow}>{'\ue627'}</span> go.mod  <span style:color={p.cyan}>{'\ue73e'}</span> README.md  <span style:color={p.blue}>{'\uf07b'} web</span></div>
          <div><span style:background={p.blue} style:color={p.background}> {'\uf07c'} ~/jumpdeck </span><span style:color={p.blue} style:background={p.green}>{'\ue0b0'}</span><span style:background={p.green} style:color={p.background}> {'\ue0a0'} main </span><span style:color={p.green}>{'\ue0b0'}</span></div>
          <div>
            <span style:color={p.green}>❯</span> <span
              class="cursor {prefs.cursorStyle}"
              class:blink={prefs.cursorBlink}
              style:--c={p.cursor}>&nbsp;</span
            >
          </div>
        </div>

        <div class="box">
          <div class="item stack">
            <div class="text"><strong>Theme</strong></div>
            <div class="themes" role="radiogroup" aria-label="Theme">
              {#each themeKeys as k (k)}
                {@const t = palette(k)}
                <label class="theme" class:on={prefs.theme === k}>
                  <input type="radio" name="theme" value={k} bind:group={prefs.theme} />
                  <span class="swatch" style:background={t.background} style:color={t.foreground}>
                    <span>Aa</span>
                    {#each [t.red, t.green, t.yellow, t.blue, t.magenta, t.cyan] as c, i (i)}<i style:background={c}></i>{/each}
                  </span>
                  {themeNames[k]}
                </label>
              {/each}
            </div>
          </div>

          <div class="item">
            <div class="text">
              <strong>Font</strong>
              <span class="muted" role="status">{terminalFont.status}</span>
              <span class="muted">Nerd Font icons work with every font.</span>
            </div>
            <div class="ctl col">
              <select aria-label="Font" value={customFont ? '' : selectedFont(prefs.fontFamily)?.value ?? systemFont} onchange={(e) => pickFont(e.currentTarget.value)}>
                <option value={systemFont}>System monospace</option>
                {#each fonts as f (f.value)}<option value={f.value}>{f.label}</option>{/each}
                <option value="">Custom…</option>
              </select>
              {#if customFont}<input aria-label="Custom font family" bind:value={prefs.fontFamily} spellcheck="false" placeholder={'"My Font", monospace'} />{/if}
            </div>
          </div>

          <div class="item">
            <div class="text"><strong>Font size</strong><span class="muted">Default size. See Shortcuts to zoom a single pane.</span></div>
            <div class="ctl">
              <input type="range" min="8" max="32" aria-label="Font size" bind:value={prefs.fontSize} />
              <span class="val">{prefs.fontSize}px</span>
            </div>
          </div>

          <div class="item">
            <div class="text"><strong>Font weight</strong></div>
            <div class="ctl">
              <input type="range" min="100" max="900" step="100" aria-label="Font weight" bind:value={prefs.fontWeight} />
              <span class="val">{prefs.fontWeight}</span>
            </div>
          </div>

          <div class="item">
            <div class="text"><strong>Line height</strong></div>
            <div class="ctl">
              <input type="range" min="1" max="2" step="0.05" aria-label="Line height" bind:value={prefs.lineHeight} />
              <span class="val">{prefs.lineHeight}×</span>
            </div>
          </div>

          <div class="item">
            <div class="text"><strong>Letter spacing</strong></div>
            <div class="ctl">
              <input type="range" min="-1" max="5" aria-label="Letter spacing" bind:value={prefs.letterSpacing} />
              <span class="val">{prefs.letterSpacing}px</span>
            </div>
          </div>

          <div class="item">
            <div class="text"><strong>Minimum contrast</strong><span class="muted">Adjusts text colors in the terminal. Try 4.5:1 for easier reading.</span></div>
            <div class="ctl">
              <input type="range" min="1" max="21" step="0.5" aria-label="Minimum contrast ratio" bind:value={prefs.minimumContrastRatio} />
              <span class="val">{prefs.minimumContrastRatio === 1 ? 'Off' : `${prefs.minimumContrastRatio}:1`}</span>
            </div>
          </div>

          <div class="item">
            <div class="text"><strong>Cursor</strong></div>
            <div class="ctl">
              {@render segmented('cursor', prefs.cursorStyle, [['block', 'Block'], ['bar', 'Bar'], ['underline', 'Underline']], (v) => (prefs.cursorStyle = v as TermPrefs['cursorStyle']))}
            </div>
          </div>

          <div class="item">
            <div class="text"><strong>Blinking cursor</strong></div>
            <div class="ctl">{@render toggle(prefs.cursorBlink, 'Blinking cursor', (on) => (prefs.cursorBlink = on))}</div>
          </div>

          <div class="item">
            <div class="text"><strong>Font ligatures</strong><span class="muted">Joins sequences like <code>=&gt;</code> and <code>!=</code> in fonts that support it.</span></div>
            <div class="ctl">{@render toggle(prefs.ligatures, 'Font ligatures', (on) => (prefs.ligatures = on))}</div>
          </div>
        </div>
        <div class="foot">
          <button onclick={() => reset(['uiTheme', 'theme', 'paneOpacity', 'wallpaperBlur', 'fontFamily', 'fontSize', 'fontWeight', 'lineHeight', 'letterSpacing', 'minimumContrastRatio', 'cursorStyle', 'cursorBlink', 'ligatures'])}>Reset appearance</button>
        </div>
      {:else if section === 'terminal'}
        <div class="head"><h3>Terminal</h3><p class="muted">Behavior of terminals in this browser.</p></div>

        <div class="box">
          <div class="item">
            <div class="text">
              <strong>Predictive echo</strong>
              <span class="muted">Shows your typing immediately instead of waiting for the server. Auto adapts to the remote shell’s response time.</span>
            </div>
            <div class="ctl">
              {@render segmented('echo', prefs.predictiveEcho, [['auto', 'Auto'], ['on', 'On'], ['off', 'Off']], (v) => (prefs.predictiveEcho = v as TermPrefs['predictiveEcho']))}
            </div>
          </div>

          <div class="item">
            <div class="text"><strong>Screen reader mode</strong><span class="muted">Exposes terminal rows and announces new output to assistive technology.</span></div>
            <div class="ctl">{@render toggle(prefs.screenReaderMode, 'Screen reader mode', (on) => (prefs.screenReaderMode = on))}</div>
          </div>

          <div class="item">
            <div class="text"><strong>Scrollback</strong><span class="muted">Lines kept per terminal in this browser.</span></div>
            <div class="ctl">
              <input
                class="short"
                type="number"
                inputmode="numeric"
                min="1000"
                max="100000"
                step="1000"
                aria-label="Scrollback lines"
                value={prefs.scrollback}
                onchange={(e) => (prefs.scrollback = num(e.currentTarget, 1000, 100000, defaultPrefs.scrollback))}
              />
              <span class="val">lines</span>
            </div>
          </div>

          <div class="item">
            <div class="text">
              <strong>Notify when long commands finish</strong>
              <span class="muted">A desktop notification when a command running 10 s or more finishes while Jumpdeck is in the background.</span>
              {#if !isSecureContext}<span class="warn-text">Browsers allow notifications only over HTTPS. <a href={HTTPS_GUIDE} target="_blank" rel="noreferrer">Set up HTTPS</a></span>
              {:else if notifyPerm === 'denied'}<span class="warn-text">Notifications are blocked for this site; allow them in the browser's site settings.</span>{/if}
            </div>
            <div class="ctl">
              <button aria-label="Test notification" onclick={testNotify} disabled={notifyPerm === 'denied'} title={notifyPerm === 'denied' ? 'Notifications are blocked for this site' : undefined}>Test</button>
              {@render toggle(prefs.notifyLongCommands, 'Notify when long commands finish', setNotify)}
            </div>
          </div>

          <div class="item">
            <div class="text">
              <strong>Play a sound</strong>
              <span class="muted">A short chime when a long command finishes in a tab you're not looking at; lower when it failed.</span>
            </div>
            <div class="ctl">
              <button aria-label="Test sound" onclick={() => chime()}>Test</button>
              {@render toggle(prefs.notifySound, 'Play a sound when long commands finish', (on) => (prefs.notifySound = on))}
            </div>
          </div>
        </div>

        <h4>Hosts</h4>
        <div class="box">
          <div class="item">
            <div class="text">
              <strong>Host alerts</strong>
              <span class="muted">
                When a host becomes unreachable, a disk passes 90%, memory passes 95%, or the 5-minute load stays above the core count: a message here, and a
                desktop notification while Jumpdeck is in the background. Only while Jumpdeck is open in this browser.
              </span>
            </div>
            <div class="ctl">{@render toggle(prefs.hostAlerts, 'Host alerts', (on) => setNotify(on, 'hostAlerts'))}</div>
          </div>
        </div>

        <h4>Clipboard</h4>
        <div class="box">
          <div class="item">
            <div class="text"><strong>Copy on select</strong><span class="muted">Selected text goes to the clipboard right away.</span></div>
            <div class="ctl">{@render toggle(prefs.copyOnSelect, 'Copy on select', (on) => (prefs.copyOnSelect = on))}</div>
          </div>
          <div class="item">
            <div class="text"><strong>Right-click pastes</strong><span class="muted">Instead of opening the browser menu.</span></div>
            <div class="ctl">{@render toggle(prefs.rightClickPaste, 'Right-click pastes', (on) => (prefs.rightClickPaste = on))}</div>
          </div>
          <div class="item">
            <div class="text">
              <strong>Confirm multi-line paste</strong>
              <span class="muted">Asks before pasting several lines into a program that would run each one.</span>
            </div>
            <div class="ctl">{@render toggle(prefs.confirmMultilinePaste, 'Confirm multi-line paste', (on) => (prefs.confirmMultilinePaste = on))}</div>
          </div>
        </div>
        <div class="foot">
          <button onclick={() => reset(['predictiveEcho', 'screenReaderMode', 'scrollback', 'notifyLongCommands', 'notifySound', 'hostAlerts', 'copyOnSelect', 'rightClickPaste', 'confirmMultilinePaste'])}>Reset terminal settings</button>
        </div>
      {:else if section === 'shortcuts'}
        <div class="head">
          <h3>Shortcuts</h3>
          <p class="muted">Select a shortcut, then press a key with Ctrl, Alt or Meta. Backspace disables it. Esc cancels. Keys use physical positions on a US keyboard.</p>
        </div>
        <div class="box">
          <div class="item">
            <div class="text">
              <strong>Scheme</strong>
              <span class="muted">Browser uses Alt+Shift for copy, search and font size to avoid browser shortcuts. Each scheme keeps its own changes in this browser.</span>
            </div>
            <div class="ctl">
              {@render segmented('scheme', prefs.shortcutScheme, [['classic', 'Classic'], ['browser', 'Browser']], (v) => (prefs.shortcutScheme = v as TermPrefs['shortcutScheme']))}
            </div>
          </div>
        </div>
        {#each shortcutGroups as group (group.title)}
          <h4>{group.title}</h4>
          <div class="box">
            {#each group.keys as action (action)}
              {@const label = actions[action][0]}
              {@const key = hint(action) || 'Disabled'}
              <div class="item binding">
                <div class="text">
                  <strong>{label}</strong>
                  {#if action === 'arrange'}
                    <span class="muted">Arrows resize, Shift+arrows swap, Alt+arrows focus, Space cycles layouts, = evens out. Esc exits.</span>
                  {:else if action === 'switchTo' || action === 'prevSpace' || action === 'nextSpace'}
                    <span class="muted">Only when the focused control or shell doesn't use the key.</span>
                  {:else if action === 'copy'}
                    <span class="muted">Ctrl+C also copies selected text. With no selection it goes to the shell.</span>
                  {:else if action === 'paste'}
                    <span class="muted">Custom keys may require clipboard permission. Native paste still works.</span>
                  {:else if action === 'sendCtrlW'}
                    <span class="muted">Search in nano without closing the tab. Jumpdeck’s fullscreen button also captures Ctrl+W, Ctrl+T and Ctrl+N in supported browsers.</span>
                  {/if}
                  {#if recording === action && keyError}<span class="warn-text" role="alert">{keyError}</span>{/if}
                </div>
                <button
                  class:primary={recording === action}
                  aria-label="{label}: {recording === action ? 'Press shortcut' : key}"
                  aria-pressed={recording === action}
                  onclick={(e) => {
                    e.currentTarget.focus()
                    keyError = ''
                    recording = recording === action ? null : action
                  }}
                  onkeydown={(e) => capture(e, action)}
                  onblur={() => (recording = null)}
                >{recording === action ? 'Press shortcut…' : key}</button>
              </div>
            {/each}
          </div>
        {/each}
        <div class="foot"><button onclick={() => (prefs.shortcuts[prefs.shortcutScheme] = {})}>Reset this scheme</button></div>
      {:else if section === 'security'}
        <div class="head"><h3>Security</h3><p class="muted">Your Jumpdeck password also unlocks the stored keys and passwords.</p></div>

        <h4>Password</h4>
        <form class="box form-group" method="post" onsubmit={changePassword}>
          <input hidden name="username" autocomplete="username" value="Jumpdeck" />
          <label>Current password <input type="password" name="password" bind:value={pw.old} required autocomplete="current-password" /></label>
          <div class="two">
            <label>New password <input type="password" name="new-password" bind:value={pw.new} required minlength="12" autocomplete="new-password" /></label>
            <label>Confirm new password <input type="password" name="confirm-password" bind:value={pw.confirm} required autocomplete="new-password" /></label>
          </div>
          <div class="actions"><button class="primary">Change password</button></div>
        </form>

        <h4>Two-factor authentication <span class="pill" class:ok={totp}>{totp ? 'On' : 'Off'}</span></h4>
        <div class="box form-group">
          {#if totp}
            <form onsubmit={disableTotp} class="col-form">
              <p class="muted">Logins ask for a code from your authenticator app. Enter your password to turn it off.</p>
              <div class="inline">
                <label class="grow">Password <input type="password" bind:value={totpPw} required autocomplete="current-password" /></label>
                <button class="danger">Turn off</button>
              </div>
            </form>
          {:else if totpSetup}
            <form onsubmit={enableTotp} class="col-form">
              <p class="muted">Add this secret to your authenticator app, then enter the 6-digit code it shows and your password.</p>
              <dl class="kv">
                <dt>Secret</dt>
                <dd><code>{totpSetup.secret}</code> <button type="button" class="icon" aria-label="Copy secret" onclick={() => copyText(totpSetup!.secret)}><Icon name="copy" /></button></dd>
                <dt>URI</dt>
                <dd><code class="wrap">{totpSetup.uri}</code> <button type="button" class="icon" aria-label="Copy URI" onclick={() => copyText(totpSetup!.uri)}><Icon name="copy" /></button></dd>
              </dl>
              <div class="two">
                <label>Authenticator code <input bind:value={totpCode} inputmode="numeric" autocomplete="one-time-code" pattern={'[0-9]{6}'} maxlength="6" required /></label>
                <label>Password <input type="password" bind:value={totpPw} required autocomplete="current-password" /></label>
              </div>
              <div class="actions">
                <button type="button" onclick={() => { totpSetup = null; totpCode = totpPw = '' }}>Cancel</button>
                <button class="primary">Turn on</button>
              </div>
            </form>
          {:else}
            <div class="inline between">
              <p class="muted">Ask for a code from an authenticator app at every login.</p>
              <button class="primary" onclick={startTotp}>Set up</button>
            </div>
          {/if}
        </div>

        <h4>Signed-in browsers</h4>
        <ul class="list">
          {#each logins as l (l.id)}
            {@const name = browserName(l.userAgent)}
            <li>
              <div class="info">
                <strong title={l.userAgent}>{name}</strong>
                <span class="muted">{l.ip} · last used {new Date(l.used).toLocaleString()}</span>
              </div>
              {#if l.current}<span class="pill ok">This browser</span>
              {:else}<button class="danger" aria-label="Sign out {name}, {l.ip}" onclick={() => signOut(`Sign out ${name}?`, `/api/auth/logins/${l.id}`)}>Sign out</button>{/if}
            </li>
          {/each}
        </ul>
        {#if logins.length > 1}<div class="foot"><button onclick={() => signOut('Sign out all other browsers?', '/api/auth/logins')}>Sign out all others</button></div>{/if}
      {:else if section === 'backup'}
        <div class="head">
          <h3>Backup & restore</h3>
          <p class="muted">Includes login and two-factor settings, hosts, credentials, trusted keys, tunnels, metrics, saved workspaces and persistent session references.</p>
        </div>
        <Backup bind:busy={backupBusy} />
        <p class="muted">Excludes browser preferences, unsaved edits, remote files, shell processes and the optional unattended unlock key.</p>
      {:else if section === 'updates'}
        {@const s = update.status}
        <div class="head"><h3>Updates</h3><p class="muted">{s?.version === 'dev' ? 'Jumpdeck, built from source' : `Jumpdeck ${s?.version ?? ''}`}</p></div>
        {#if s && !s.supported}
          <p class="blank muted">This build can't update itself. Pull the source and build it again, or use a released version.</p>
        {:else if s}
          <div class="box">
            <div class="item">
              <div class="text">
                <strong>{s.latest ? `Jumpdeck ${s.latest.version} is available` : s.checkFailed ? 'Could not check for updates' : 'No update available'}</strong>
                {#if s.latest && s.failed === s.latest.version}<span class="warn-text">This version didn't start last time and was undone. The server's log says why.</span>{/if}
                <span class="muted" role="status">{updateBusy || (s.latest ? 'Installs with one click. If it doesn\'t start, Jumpdeck goes back by itself.' : s.off ? 'Not looking for updates.' : 'Jumpdeck looks once a day.')}</span>
              </div>
              <div class="ctl">
                <button disabled={busy} onclick={() => runUpdate('Checking…', () => checkUpdate(true))}>Check now</button>
                {#if s.latest}
                  {@const version = s.latest.version}
                  <button class="primary" disabled={busy} onclick={() => runUpdate('Preparing…', () => installUpdate(version, (step) => (updateBusy = `${step}…`)))}>Update</button>
                {/if}
              </div>
            </div>
            {#if s.latest?.notes}<div class="item notes">{s.latest.notes}</div>{/if}
            <div class="item">
              <div class="text"><strong>Look for updates</strong><span class="muted">Asks GitHub once a day while Jumpdeck is open. Sends nothing about you or your servers.</span></div>
              <div class="ctl">{@render toggle(!s.off, 'Look for updates', setUpdateChecks)}</div>
            </div>
            {#if s.previous}
              {@const { version, copied } = s.previous}
              {@const updated = new Date(copied).toLocaleString()}
              <div class="item" class:stack={back}>
                <div class="text">
                  <strong>Go back to {version ? `Jumpdeck ${version}` : 'the installed version'}</strong>
                  <span class="muted">The version you used until the update on {updated}.</span>
                </div>
                {#if !back}
                  <div class="ctl"><button disabled={busy} onclick={() => (back = { data: 'keep', password: '' })}>Go back…</button></div>
                {:else}
                  {@const { data, password } = back}
                  <form class="form" onsubmit={(e) => { e.preventDefault(); runUpdate('Going back…', () => goBack(version, data === 'keep', password)) }}>
                    <div role="radiogroup" aria-label="Which data to use">
                      <label class="check"><input type="radio" name="back-data" value="keep" bind:group={back.data} disabled={busy} aria-describedby="back-keep" /> Keep my current data</label>
                      <p class="muted choice" id="back-keep">Only what the older version has no place for is lost, such as settings that are new in {s.version}.</p>
                      <label class="check"><input type="radio" name="back-data" value="old" bind:group={back.data} disabled={busy} aria-describedby="back-old" /> Use the data from before the update</label>
                      <p class="muted choice" id="back-old">For when the update damaged your data. Everything changed in Jumpdeck since {updated} is lost, such as new hosts and credentials, and your password is the one from then. Terminals opened since then keep running but are no longer listed, so end them first.</p>
                    </div>
                    <label>Current Jumpdeck password <input type="password" required autocomplete="current-password" enterkeyhint="done" disabled={busy} bind:value={back.password} /></label>
                    <p class="muted">Jumpdeck restarts and you log in again. Plain shells end; agent and tmux sessions keep running.</p>
                    <div class="actions">
                      <button type="button" disabled={busy} onclick={() => (back = null)}>Cancel</button>
                      <button class="danger" disabled={busy}>Go back and restart</button>
                    </div>
                  </form>
                {/if}
              </div>
            {/if}
          </div>
        {/if}
        <p class="muted"><a href="https://github.com/mahdiyari/jumpdeck" target="_blank" rel="noreferrer">Source code</a> · <a href="/licenses.txt" target="_blank">Licenses</a></p>
      {:else if section === 'credentials'}
        <div class="head with-action">
          <div><h3>Credentials</h3><p class="muted">Private keys and passwords hosts log in with. Stored encrypted.</p></div>
          {#if !cf}<button class="primary" onclick={() => (cf = {})}>+ Add credential</button>{/if}
        </div>

        {#if cf}
          <div class="box form-group">
            <h4 class="in">{cf.cred ? `Edit ${cf.cred.name}` : 'New credential'}</h4>
            {#key cf}<CredentialForm cred={cf.cred} onclose={() => (cf = null)} onsaved={() => { cf = null; loadCreds() }} />{/key}
          </div>
        {/if}

        {#if creds.length}
          <ul class="list">
            {#each creds as c (c.id)}
              <li>
                <span class="kind" title={c.kind === 'key' ? 'Private key' : 'Password'}><Icon name={c.kind === 'key' ? 'key-round' : 'rectangle-ellipsis'} /></span>
                <div class="info">
                  <strong>{c.name}</strong>
                  {#if c.publicKey}
                    <span class="pub">
                      <code title={c.publicKey}>{c.publicKey}</code>
                      <button class="icon" title="Copy public key" aria-label="Copy public key of {c.name}" onclick={() => copyText(c.publicKey)}><Icon name="copy" size={14} /> Copy public key</button>
                    </span>
                  {:else}
                    <span class="muted">Password</span>
                  {/if}
                </div>
                <button aria-label="Edit {c.name}" onclick={() => {
                  cf = { cred: c }
                  if (viewport.mobile) tick().then(() => settings.querySelector('form')?.scrollIntoView())
                }}>Edit</button>
                <button class="danger" aria-label="Delete {c.name}" onclick={() => delCred(c)}>Delete</button>
              </li>
            {/each}
          </ul>
        {:else if !cf}
          <p class="blank muted">No credentials yet. Hosts can also use your ssh-agent.</p>
        {/if}
      {:else}
        <div class="head with-action">
          <div><h3>Known hosts</h3><p class="muted">Host keys you trusted. A changed key blocks the connection until you confirm it.</p></div>
          {#if known.length > 5}<input type="search" placeholder="Filter" aria-label="Filter known hosts" bind:value={knownFilter} />{/if}
        </div>
        {#if filteredKnown.length}
          <ul class="list">
            {#each filteredKnown as k (`${k.host}:${k.port}`)}
              <li>
                <div class="info">
                  <strong class="mono">{k.host}:{k.port}</strong>
                  <span class="muted"><span class="mono">{k.keyType}</span> · trusted {new Date(k.firstSeen * 1000).toLocaleDateString()}</span>
                  <code class="fp" title={k.fingerprint}>{k.fingerprint}</code>
                </div>
                <button class="danger" aria-label="Forget {k.host}:{k.port}" onclick={() => delKnown(k)}>Forget</button>
              </li>
            {/each}
          </ul>
        {:else}
          <p class="blank muted">{known.length ? 'No matches.' : 'No trusted host keys yet.'}</p>
        {/if}
      {/if}
    </div>
    {/if}
  </div>
</Modal>

<style>
  .settings { display: grid; grid-template-columns: 190px minmax(0, 1fr); grid-template-rows: minmax(0, 1fr); height: 100%; }
  nav { display: flex; flex-direction: column; overflow: auto; gap: 2px; padding: 12px 8px; border-right: 1px solid var(--line); background: var(--bg); }
  nav button { display: flex; align-items: center; gap: 10px; text-align: left; background: none; border: 0; padding: 7px 10px; border-radius: 6px; color: var(--muted); }
  nav button:hover:not(:disabled) { background: var(--bg3); color: var(--fg); }
  nav button.on { background: var(--bg3); color: var(--fg); box-shadow: inset 2px 0 var(--accent); }

  /* Positioned: the visually hidden radio inputs below must scroll with the content, not stretch the dialog. */
  .content { position: relative; overflow: auto; padding: 20px 28px 28px; }
  .head { margin-bottom: 16px; }
  .head h3 { font-size: 16px; color: var(--fg); text-transform: none; letter-spacing: 0; margin: 0 0 4px; }
  .head p { margin: 0; }
  .head.with-action { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; }
  h4 { margin: 22px 0 8px; font-size: 12px; font-weight: 600; color: var(--muted); text-transform: uppercase; letter-spacing: 0.05em; display: flex; align-items: center; gap: 8px; }
  h4.in { margin: 0 0 4px; }

  .box { border: 1px solid var(--line); border-radius: 8px; background: var(--bg); }
  .item { display: flex; align-items: center; justify-content: space-between; gap: 24px; padding: 12px 16px; }
  .item + .item { border-top: 1px solid var(--line); }
  .item.stack { flex-direction: column; align-items: stretch; gap: 10px; }
  .text { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .text .muted { font-size: 12px; }
  .ctl { display: flex; align-items: center; gap: 8px; flex: none; }
  .ctl.col { flex-direction: column; align-items: stretch; width: 240px; }
  .val { color: var(--muted); font-variant-numeric: tabular-nums; min-width: 36px; }
  .short { width: 100px; }
  .warn-text { color: var(--warn); font-size: 12px; }
  .foot { display: flex; justify-content: flex-end; margin-top: 12px; }

  .form-group { display: flex; flex-direction: column; gap: 10px; padding: 16px; }
  .form-group label, .col-form label { display: flex; flex-direction: column; gap: 4px; color: var(--muted); }
  .col-form { display: flex; flex-direction: column; gap: 10px; }
  .col-form p, .inline p { margin: 0; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
  .actions { display: flex; justify-content: flex-end; gap: 8px; }
  .inline { display: flex; align-items: flex-end; gap: 8px; }
  .inline.between { align-items: center; justify-content: space-between; }
  .pill { font-size: 11px; padding: 1px 7px; border-radius: 10px; background: var(--bg3); color: var(--muted); letter-spacing: 0; }
  .pill.ok { background: color-mix(in srgb, var(--ok) 15%, transparent); color: var(--ok); }
  button.danger { color: var(--bad); }
  button.danger:hover:not(:disabled) { background: color-mix(in srgb, var(--bad) 12%, transparent); border-color: var(--bad); }

  .choice { margin: 0 0 12px 27px; }
  .notes { white-space: pre-wrap; overflow-wrap: anywhere; }
  .binding { padding-block: 8px; }
  .binding button { font-family: var(--mono); min-width: 160px; }
  .preview { border: 1px solid var(--line); border-radius: 8px; padding: 12px 14px; margin-bottom: 16px; overflow: hidden; }
  .preview div { white-space: pre; }
  .cursor { display: inline-block; width: 0.6em; }
  .cursor.block { background: var(--c); }
  .cursor.bar { box-shadow: inset 2px 0 var(--c); }
  .cursor.underline { box-shadow: inset 0 -2px var(--c); }
  .cursor.blink { animation: blink 1s step-end infinite; }
  @keyframes blink { 50% { opacity: 0; } }

  .themes { display: grid; grid-template-columns: repeat(auto-fill, minmax(140px, 1fr)); gap: 10px; }
  .theme { display: flex; flex-direction: column; gap: 6px; padding: 6px; border: 1px solid var(--line); border-radius: 8px; cursor: pointer; color: var(--muted); }
  .theme:hover { border-color: var(--muted); }
  .theme.on { border-color: var(--accent); color: var(--fg); box-shadow: 0 0 0 1px var(--accent); }
  .theme:has(input:focus-visible) { outline: 2px solid var(--accent); outline-offset: 2px; }
  .theme input, .seg input { position: absolute; opacity: 0; pointer-events: none; }
  .swatch { display: flex; align-items: center; gap: 4px; height: 44px; padding: 0 10px; border-radius: 5px; font-family: var(--mono); }
  .swatch span { margin-right: auto; font-weight: 600; }
  .swatch i { width: 8px; height: 8px; border-radius: 50%; }

  .seg { display: inline-flex; border: 1px solid var(--line); border-radius: 6px; overflow: hidden; }
  .seg label { padding: 4px 12px; cursor: pointer; color: var(--muted); background: var(--bg3); }
  .seg label + label { border-left: 1px solid var(--line); }
  .seg label:hover { color: var(--fg); }
  .seg label.on { background: var(--primary); color: var(--on-primary); }
  .seg label:has(input:focus-visible) { outline: 2px solid var(--accent); outline-offset: -2px; }

  .switch { appearance: none; position: relative; width: 34px; height: 20px; padding: 0; border-radius: 10px; background: var(--bg3); border: 1px solid var(--line); cursor: pointer; transition: background 0.15s; }
  .switch::after { content: ''; position: absolute; top: 2px; left: 2px; width: 14px; height: 14px; border-radius: 50%; background: var(--muted); transition: transform 0.15s, background 0.15s; }
  .switch:checked { background: var(--primary); border-color: var(--primary-hover); }
  .switch:checked::after { transform: translateX(14px); background: #fff; }
  .switch:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }

  .list { list-style: none; margin: 0; padding: 0; border: 1px solid var(--line); border-radius: 8px; background: var(--bg); }
  .list li { display: flex; align-items: center; gap: 12px; padding: 10px 14px; }
  .list li + li { border-top: 1px solid var(--line); }
  .list .info { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 3px; }
  .kind { width: 32px; height: 32px; flex: none; display: grid; place-items: center; border-radius: 6px; background: var(--bg3); color: var(--muted); }
  .pub { display: flex; align-items: center; gap: 6px; min-width: 0; }
  .pub code, .fp { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--muted); }
  .blank { padding: 28px; text-align: center; border: 1px dashed var(--line); border-radius: 8px; margin: 0; }
  input[type='search'] { width: 200px; }

  .pages { grid-template-columns: minmax(0, 1fr); }
  .pages nav { border: 0; }
  .pages nav button { flex: none; min-height: 48px; color: var(--fg); font-size: 15px; }
  .pages nav button::after { content: '›'; margin-left: auto; color: var(--muted); }
  .back { margin-bottom: 12px; color: var(--accent); }
  @container (min-height: 320px) {
    .back { position: sticky; top: 0; z-index: 1; }
    .pages .content { scroll-padding-top: 52px; }
  }
  .toggle { display: grid; place-items: center; cursor: pointer; }
  .pages .toggle, .pages .seg label { min-width: 44px; min-height: 44px; }
  .pages .seg label { display: grid; place-items: center; }
  .pages :is(.pub code, .fp) { white-space: normal; overflow-wrap: anywhere; }
  .pages .pub { flex-direction: column; align-items: flex-start; }
  @container (max-width: 760px) {
    .settings:not(.pages) { grid-template-columns: minmax(0, 1fr); grid-template-rows: auto minmax(0, 1fr); }
    .settings:not(.pages) nav { flex-direction: row; overflow-x: auto; border-right: 0; border-bottom: 1px solid var(--line); padding: 6px; }
    nav button { flex: none; }
    nav button.on { box-shadow: inset 0 -2px var(--accent); }
    .list li { flex-wrap: wrap; }
    .list .info { flex-basis: calc(100% - 44px); }
    .inline .grow { flex-basis: 100%; }
    .form-group :is(label, input, select) { min-width: 0; }
    .content { padding: 16px; }
    .item { flex-direction: column; align-items: stretch; gap: 8px; }
    .ctl, .inline, .actions, .head.with-action { flex-wrap: wrap; }
    .ctl.col { width: auto; }
    .two { grid-template-columns: minmax(0, 1fr); }
    .seg { flex-wrap: wrap; }
    .seg label { flex: auto; padding: 10px 6px; text-align: center; }
  }
  @container (max-height: 220px) {
    .settings { height: auto; }
    .content { overflow: visible; }
  }
</style>
