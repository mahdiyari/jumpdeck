import { focusPane } from './workspace.svelte'

/** Shows a system notification if the user allowed them. A click brings Jumpdeck, and `pane` if given, forward. */
export async function notify(title: string, body: string, pane?: string) {
  if (window.Notification?.permission !== 'granted') return
  try {
    const n = new Notification(title, { body })
    n.onclick = () => {
      window.focus()
      if (pane) focusPane(pane)
      n.close()
    }
  } catch {
    // Chrome on Android has no constructor: only a service worker can show them. public/sw.js handles the click.
    await navigator.serviceWorker.register('/sw.js')
    await (await navigator.serviceWorker.ready).showNotification(title, { body, data: pane, icon: '/icon-192.png' })
  }
}

navigator.serviceWorker?.addEventListener('message', (e) => e.data && focusPane(e.data))
