// The wallpaper image, per browser. In IndexedDB: localStorage can't hold a few megabytes, and the Cache API needs HTTPS.
export const wallpaper = $state({ url: '' })

async function images<T>(mode: IDBTransactionMode, run: (s: IDBObjectStore) => IDBRequest<T>) {
  const opened = Promise.withResolvers<IDBDatabase>()
  const open = indexedDB.open('jd', 1)
  open.onupgradeneeded = () => open.result.createObjectStore('images')
  open.onsuccess = () => opened.resolve(open.result)
  open.onerror = () => opened.reject(open.error)
  const db = await opened.promise
  const done = Promise.withResolvers<T>()
  const tx = db.transaction('images', mode)
  const r = run(tx.objectStore('images'))
  tx.oncomplete = () => done.resolve(r.result)
  tx.onabort = () => done.reject(tx.error)
  return done.promise.finally(() => db.close())
}

function show(image?: Blob) {
  URL.revokeObjectURL(wallpaper.url)
  wallpaper.url = image ? URL.createObjectURL(image) : ''
}

export async function setWallpaper(file: File) {
  const url = URL.createObjectURL(file)
  try {
    const img = new Image()
    img.src = url
    await img.decode()
  } catch {
    throw new Error(`This browser can't show ${file.name} as an image`)
  } finally {
    URL.revokeObjectURL(url)
  }
  await images('readwrite', (s) => s.put(file, 'wallpaper'))
  show(file)
}

export async function removeWallpaper() {
  await images('readwrite', (s) => s.delete('wallpaper'))
  show()
}

images<Blob | undefined>('readonly', (s) => s.get('wallpaper')).then(show, (e) => console.warn('wallpaper', e))
