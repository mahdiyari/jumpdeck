// PWA install prompt. Imported by main.ts so the event, which can fire before Workspace mounts, isn't missed.
type InstallEvent = Event & { prompt: () => Promise<void> }

export const install = $state<{ prompt: InstallEvent | null; standalone: boolean }>({
  prompt: null,
  standalone: matchMedia('(display-mode: standalone)').matches,
})

addEventListener('beforeinstallprompt', (e) => {
  e.preventDefault()
  install.prompt = e as InstallEvent
})
addEventListener('appinstalled', () => (install.prompt = null))

export async function promptInstall() {
  const e = install.prompt
  if (!e) return
  install.prompt = null // a prompt can only be shown once
  await e.prompt()
}
