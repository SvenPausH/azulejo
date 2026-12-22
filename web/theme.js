// Display settings (colors, size, view), stored per browser.
// Loaded before the stylesheet so the page never flashes in the wrong look.
(() => {
  const OPTIONS = {
    theme: ['auto', 'light', 'dark', 'contrast'],
    size: ['normal', 'large', 'xlarge'],
    view: ['tiles', 'list'],
  };
  const dark = window.matchMedia('(prefers-color-scheme: dark)');
  const contrast = window.matchMedia('(prefers-contrast: more)');
  function get(name) {
    const v = localStorage.getItem('azulejo.' + name);
    return OPTIONS[name].includes(v) ? v : OPTIONS[name][0];
  }
  function apply() {
    const t = get('theme');
    const isDark = t === 'dark' || (t !== 'light' && dark.matches);
    const high = t === 'contrast' || (t === 'auto' && contrast.matches);
    const data = document.documentElement.dataset;
    data.theme = isDark ? 'dark' : 'light';
    data.contrast = high ? 'high' : 'normal';
    data.size = get('size');
    data.view = get('view');
    const meta = document.querySelector('meta[name=theme-color]');
    if (meta) meta.setAttribute('content', high ? (isDark ? '#000000' : '#ffffff') : isDark ? '#0f141c' : '#1d4f91');
  }
  function set(name, value) {
    if (value === OPTIONS[name][0]) localStorage.removeItem('azulejo.' + name);
    else localStorage.setItem('azulejo.' + name, value);
    apply();
  }
  dark.addEventListener('change', apply);
  contrast.addEventListener('change', apply);
  apply();
  window.azulejoDisplay = { get, set };
})();
