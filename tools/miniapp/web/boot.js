const boot = document.querySelector('#boot');

try {
  // A standalone session never fetches a messenger SDK. An embedded viewer
  // obtains its verified transport from the parent dashboard.
  const launch = new URLSearchParams(location.hash.slice(1));
  // Remember a messenger launch before the SDK reads the hash, so a failed
  // verification never falls back to the browser cookie sign-in.
  if (launch.has('tgWebAppData')) document.documentElement.dataset.launch = 'telegram';
  if (launch.has('tgWebAppData') && !window.Telegram?.WebApp && !window.frameElement?.loginSession) {
    await new Promise((resolve, reject) => {
      const sdk = document.createElement('script');
      sdk.src = 'https://telegram.org/js/telegram-web-app.js?65';
      sdk.onload = resolve;
      sdk.onerror = reject;
      document.head.append(sdk);
    });
  }
  window.watcherTheme?.connect(window.Telegram?.WebApp);
  window.Telegram?.WebApp?.ready();
  if (boot.dataset.entry === 'dashboard') {
    const { ready } = await import('/dashboard.js');
    await ready;
  } else {
    await import('/app.js');
  }
  boot.hidden = true;
} catch {
  boot.dataset.failed = '';
  boot.querySelector('[role="status"]').textContent = boot.dataset.bootError;
}
