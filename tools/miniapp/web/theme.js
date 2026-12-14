// Runs before the first paint, including the loading and sign-in screens.
window.watcherTheme = (() => {
  const root = document.documentElement;
  const system = matchMedia('(prefers-color-scheme: dark)');
  const key = 'watcher.appearance';
  const scheme = value => value === 'dark' || value === 'light' ? value : null;
  const host = window.frameElement?.loginSession && parent.document.documentElement;
  // The SDK can arrive after the loading screen. Only derive a color hint
  // from the launch fragment, never identity or a CSS value.
  function launchScheme() {
    const current = scheme(window.Telegram?.WebApp?.colorScheme);
    if (current) return current;
    const launch = new URLSearchParams(location.hash.slice(1));
    if (!launch.has('tgWebAppData')) return null;
    try {
      const color = JSON.parse(launch.get('tgWebAppThemeParams'))?.bg_color;
      if (typeof color !== 'string' || !/^#[0-9a-f]{6}$/i.test(color)) return null;
      const [r, g, b] = color.slice(1).match(/../g).map(pair => parseInt(pair, 16));
      // Match Telegram's perceived brightness threshold until colorScheme is available.
      return 0.299 * r ** 2 + 0.587 * g ** 2 + 0.114 * b ** 2 < 120 ** 2 ? 'dark' : 'light';
    } catch { return null; }
  }

  let telegram;
  let hint = launchScheme();

  function apply() {
    root.dataset.theme = scheme(host?.dataset.theme) || scheme(root.dataset.appearance) ||
      scheme(telegram?.colorScheme) || hint || (system.matches ? 'dark' : 'light');
    const color = getComputedStyle(root).getPropertyValue('--paper').trim();
    if (!/^#[0-9a-f]{6}$/i.test(color)) return;
    document.querySelector('meta[name=theme-color]').content = color;
    try {
      telegram?.setHeaderColor?.(color);
      telegram?.setBackgroundColor?.(color);
      telegram?.setBottomBarColor?.(color);
    } catch {
      // Older Telegram versions accept only theme keys.
    }
  }

  function select(value) {
    const mode = scheme(value) || 'auto';
    root.dataset.appearance = mode;
    const radio = document.querySelector(`.appearance input[value="${mode}"]`);
    if (radio) radio.checked = true;
    apply();
  }

  let saved;
  try { saved = localStorage.getItem(key); } catch { /* Storage can be disabled. */ }
  select(saved);
  if (host) {
    const observer = new MutationObserver(apply);
    observer.observe(host, { attributes: true, attributeFilter: ['data-theme'] });
    window.addEventListener('pagehide', () => observer.disconnect(), { once: true });
  }
  system.addEventListener('change', apply);
  window.addEventListener('storage', event => {
    if (event.key === key || event.key === null) select(event.newValue);
  });

  return {
    connect(webApp) {
      telegram = webApp;
      hint = null;
      telegram?.onEvent?.('themeChanged', apply);
      apply();
    },
    choose(mode) {
      select(mode);
      try { localStorage.setItem(key, root.dataset.appearance); } catch { /* Keep it for this page. */ }
    },
  };
})();
