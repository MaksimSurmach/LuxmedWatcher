// Do not cache the dashboard or put appointment details on a lock screen.
self.addEventListener('push', event => {
  const messages = {
    pl: 'Otwórz aplikację, aby zobaczyć aktualizację.',
    ru: 'Откройте приложение, чтобы увидеть обновление.',
    uk: 'Відкрийте застосунок, щоб переглянути оновлення.',
    be: 'Адкрыйце праграму, каб паглядзець абнаўленне.',
  };
  const body = messages[navigator.language?.split('-')[0]] || 'Open the app to view your update.';
  event.waitUntil(self.registration.showNotification('Watcher', { body }));
});

self.addEventListener('notificationclick', event => {
  event.notification.close();
  event.waitUntil(self.clients.openWindow('/app'));
});
