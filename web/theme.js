// Loaded before the stylesheet so the page never flashes in the wrong theme.
(() => {
  const KEY = 'azulejo.theme';
  const media = window.matchMedia('(prefers-color-scheme: dark)');
  function get() {
    const t = localStorage.getItem(KEY);
    return t === 'light' || t === 'dark' ? t : 'auto';
  }
  function apply() {
    const t = get();
    const root = document.documentElement;
    if (t === 'auto') root.removeAttribute('data-theme'); else root.setAttribute('data-theme', t);
    const dark = t === 'dark' || (t === 'auto' && media.matches);
    const meta = document.querySelector('meta[name=theme-color]');
    if (meta) meta.setAttribute('content', dark ? '#0f141c' : '#1d4f91');
  }
  function set(t) {
    if (t === 'auto') localStorage.removeItem(KEY); else localStorage.setItem(KEY, t);
    apply();
  }
  media.addEventListener('change', apply);
  document.addEventListener('DOMContentLoaded', apply);
  apply();
  window.azulejoTheme = { get, set };
})();
