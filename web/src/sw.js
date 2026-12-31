// Сторінка відкривається без мережі: усі її файли лежать у кеші. Нова версія
// вмикається одразу, як завантажилася (SITE-9c): відкриті вкладки дочитують свою з кешу попередньої.
const VERSION = '__VERSION__'
const FILES = __FILES__

self.addEventListener('install', e => {
  e.waitUntil(caches.open(VERSION).then(c => c.addAll(FILES.map(f => new Request(f, { cache: 'reload' })))).then(() => self.skipWaiting()))
})
self.addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(names => Promise.all(names.filter(n => n.startsWith('holdfast-') && n !== VERSION).slice(0, -1).map(n => caches.delete(n)))))
})
self.addEventListener('fetch', e => {
  if (e.request.method !== 'GET' || new URL(e.request.url).origin !== location.origin) return
  e.respondWith(caches.open(VERSION).then(async c =>
    await c.match(e.request, { ignoreSearch: true }) ?? await caches.match(e.request, { ignoreSearch: true }) ?? await fetch(e.request)))
})
