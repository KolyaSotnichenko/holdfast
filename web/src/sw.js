// Сторінка відкривається без мережі: усі її файли лежать у кеші. Нова версія вмикається,
// коли закрито всі вкладки зі старою.
const VERSION = '__VERSION__'
const FILES = __FILES__

self.addEventListener('install', e => {
  e.waitUntil(caches.open(VERSION).then(c => c.addAll(FILES.map(f => new Request(f, { cache: 'reload' })))))
})
self.addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(names => Promise.all(names.filter(n => n.startsWith('holdfast-') && n !== VERSION).map(n => caches.delete(n)))))
})
self.addEventListener('fetch', e => {
  if (e.request.method !== 'GET' || new URL(e.request.url).origin !== location.origin) return
  e.respondWith(caches.open(VERSION).then(async c =>
    await c.match(e.request, { ignoreSearch: true }) ?? await fetch(e.request)))
})
