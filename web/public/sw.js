// For notifications on Chrome for Android (src/notify.ts). It caches nothing and handles no requests.
addEventListener('notificationclick', (e) => {
  e.notification.close()
  e.waitUntil(
    clients.matchAll({ type: 'window', includeUncontrolled: true }).then(async ([page]) => {
      if (!page) return clients.openWindow('/')
      page.postMessage(e.notification.data)
      await page.focus()
    }),
  )
})
