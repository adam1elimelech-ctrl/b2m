package app

// serviceWorkerJS shows push notifications and opens the right screen when one is tapped.
// It does not cache pages, so updates always arrive immediately.
const serviceWorkerJS = `self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', e => e.waitUntil(self.clients.claim()));
self.addEventListener('push', e => {
  let d = {};
  try { d = e.data ? e.data.json() : {}; } catch (err) { d = {title: 'B2ME', body: e.data ? e.data.text() : ''}; }
  e.waitUntil(self.registration.showNotification(d.title || 'B2ME', {
    body: d.body || '', icon: '/assets/icon-192.png', badge: '/assets/favicon-32.png',
    tag: d.tag || undefined, renotify: !!d.tag, dir: 'rtl', lang: 'he', data: {url: d.url || '/app'}
  }));
});
self.addEventListener('notificationclick', e => {
  e.notification.close();
  const url = new URL((e.notification.data && e.notification.data.url) || '/app', self.location.origin).href;
  e.waitUntil(self.clients.matchAll({type: 'window', includeUncontrolled: true}).then(list => {
    for (const c of list) {
      if (new URL(c.url).origin === self.location.origin && 'focus' in c) {
        c.postMessage({b2meOpen: url});
        return c.focus();
      }
    }
    return self.clients.openWindow(url);
  }));
});
`
