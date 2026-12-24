'use strict';
(() => {
  const $ = (s, root = document) => root.querySelector(s);
  const $$ = (s, root = document) => [...root.querySelectorAll(s)];

  // Small DOM builder: never uses innerHTML, so user data is always text.
  function h(tag, attrs = {}, ...kids) {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v === undefined || v === null || v === false) continue;
      if (k === 'class') el.className = v;
      else if (k === 'style') Object.entries(v).forEach(([p, x]) => el.style.setProperty(p, x));
      else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
      else if (k === 'dataset') Object.assign(el.dataset, v);
      else el.setAttribute(k, v === true ? '' : v);
    }
    for (const kid of kids.flat()) {
      if (kid === null || kid === undefined || kid === false) continue;
      el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
    }
    return el;
  }

  const state = { data: null, editMode: false, view: 'tiles', users: [], adminTiles: [], backup: null, serverFiles: [], serverError: '' };

  // ---------- API ----------
  async function api(method, url, body) {
    const opt = { method, headers: { 'X-Azulejo': '1' }, credentials: 'same-origin' };
    if (body instanceof FormData) opt.body = body;
    else if (body !== undefined) {
      opt.headers['Content-Type'] = 'application/json';
      opt.body = JSON.stringify(body);
    }
    const res = await fetch(url, opt);
    let data = null;
    try { data = await res.json(); } catch { /* empty */ }
    if (!res.ok) throw Object.assign(new Error((data && data.error) || `Fehler ${res.status}`), { code: data && data.code });
    return data;
  }

  function toast(msg, ms = 5000) {
    const t = $('#toast');
    t.textContent = msg;
    clearTimeout(toast.timer);
    toast.timer = setTimeout(() => { t.textContent = ''; }, ms);
  }

  function showErr(form, msg) {
    const p = $('.err', form);
    p.textContent = msg || '';
    p.hidden = !msg;
  }

  // Reads a short message to screen readers without showing it.
  function announce(msg) { $('#live').textContent = msg; }

  // Re-rendering replaces elements. Controls with a data-fk key get the keyboard focus back,
  // also when they moved to another place. If the control is gone, `fallback` gets it.
  function keepFocus(root, render, fallback) {
    const key = root.contains(document.activeElement) ? document.activeElement.dataset.fk : null;
    render();
    if (!key) return;
    const plain = key.replace('fav-', '');
    const usable = (el) => el && !el.disabled && el.offsetParent !== null;
    const target = [key, key.replace('up:', 'down:'), key.replace('down:', 'up:'), plain]
      .map((k) => $(`[data-fk="${CSS.escape(k)}"]`, root)).find(usable) || fallback();
    if (target) target.focus();
  }

  // ---------- panels that open below a button ----------
  function disclosure(btn, panel) {
    const toggle = (open) => {
      panel.hidden = !open;
      btn.setAttribute('aria-expanded', String(open));
    };
    btn.addEventListener('click', () => toggle(panel.hidden));
    const inside = (el) => el && (btn.contains(el) || panel.contains(el));
    document.addEventListener('click', (e) => { if (!inside(e.target)) toggle(false); });
    for (const el of [btn, panel]) {
      el.addEventListener('keydown', (e) => {
        if (e.key !== 'Escape' || panel.hidden) return;
        toggle(false);
        btn.focus();
      });
      el.addEventListener('focusout', (e) => { if (e.relatedTarget && !inside(e.relatedTarget)) toggle(false); });
    }
    return toggle;
  }

  // ---------- display settings ----------
  const display = window.azulejoDisplay;
  const displayPanel = $('#display-panel');
  disclosure($('#display-btn'), displayPanel);
  for (const name of ['theme', 'size', 'view']) {
    $(`input[name=${name}][value=${display.get(name)}]`, displayPanel).checked = true;
  }
  displayPanel.addEventListener('change', (e) => {
    display.set(e.target.name, e.target.value);
    if (e.target.name === 'view' && state.data) renderTiles();
  });

  // ---------- network ----------
  const NET_KEY = 'azulejo.net';
  function netOverride() { return localStorage.getItem(NET_KEY) || 'auto'; }
  function isInternal() {
    const o = netOverride();
    if (o === 'internal') return true;
    if (o === 'external') return false;
    return !!(state.data && state.data.network.internal);
  }
  function renderNet() {
    const b = $('#net-badge');
    const internal = isInternal();
    const manual = netOverride() !== 'auto';
    b.className = 'net-badge ' + (internal ? 'internal' : 'external') + (manual ? ' override' : '');
    b.textContent = (internal ? 'Heimnetz' : 'Unterwegs') + (manual ? ' (manuell)' : '');
    const n = state.data.network;
    b.title = `Erkannt: ${n.internal ? 'Heimnetz' : 'von außen'} (IP ${n.client_ip || '?'}, über ${n.reason === 'host' ? 'Hostname' : 'IP-Adresse'}).\nKlicken zum manuellen Umschalten.`;
    $('#net-detail').textContent = `Deine IP: ${n.client_ip || 'unbekannt'}`;
  }
  $('#net-badge').addEventListener('click', () => {
    const o = netOverride();
    if (o === 'auto') {
      localStorage.setItem(NET_KEY, state.data.network.internal ? 'external' : 'internal');
    } else {
      localStorage.removeItem(NET_KEY);
    }
    renderNet();
    renderTiles();
    toast(netOverride() === 'auto' ? 'Netzwerk wieder automatisch erkannt.' : 'Netzwerk manuell umgeschaltet.');
  });

  // Decide which link a tile opens and which links are usable.
  function linkInfo(t) {
    const hasI = !!t.internal_url, hasE = !!t.external_url;
    const internal = isInternal();
    let kind;
    if (!internal) kind = hasE ? 'external' : 'internal';
    else if (hasI && hasE) kind = t.preferred === 'internal' ? 'internal' : 'external';
    else kind = hasI ? 'internal' : 'external';
    const url = kind === 'internal' ? t.internal_url : t.external_url;
    const internalOff = !internal && hasI;
    return { hasI, hasE, kind, url, internalOff, unavailable: kind === 'internal' && internalOff };
  }

  // ---------- rendering ----------
  function canEdit(t) {
    const u = state.data.user;
    if (!u) return false;
    return t.owner_id === null ? u.is_admin : t.owner_id === u.id;
  }

  function logoEl(t, cls = 'logo') {
    if (t.icon) {
      return h('div', { class: cls }, h('img', { src: t.icon, alt: '', loading: 'lazy' }));
    }
    const letter = (t.title || '?').trim().charAt(0).toUpperCase();
    return h('div', { class: cls + ' letter', 'aria-hidden': 'true' }, letter);
  }

  function isFav(t) { return (state.data.favorites || []).includes(t.id); }

  async function toggleFav(t) {
    try {
      await api(isFav(t) ? 'DELETE' : 'POST', `/api/favorites/${t.id}`);
      await load();
    } catch (err) { toast(err.message); }
  }

  // Moves one id next to another one and saves the new order.
  async function reorder(id, targetId, after, inFav) {
    const all = inFav ? state.data.favorites : state.data.tiles.filter(canEdit).map((t) => t.id);
    const ids = all.filter((x) => x !== id);
    ids.splice(ids.indexOf(targetId) + (after ? 1 : 0), 0, id);
    try {
      if (inFav) await api('PUT', '/api/favorites', ids);
      else await api('POST', '/api/tiles/order', ids);
      await load();
      return true;
    } catch (err) { toast(err.message); return false; }
  }

  async function moveTile(t, step, siblings, inFav) {
    const i = siblings.indexOf(t);
    const other = siblings[i + step];
    if (other && await reorder(t.id, other.id, step > 0, inFav)) {
      announce(`${t.title}: Position ${i + step + 1} von ${siblings.length}`);
    }
  }

  // Black or white, whichever is easier to read on the given #rrggbb color.
  function textOn(color) {
    const [r, g, b] = [1, 3, 5].map((i) => {
      const c = parseInt(color.slice(i, i + 2), 16) / 255;
      return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * b > 0.179 ? '#000' : '#fff';
  }

  // One entry, used by the tile view and the list view (the look is only CSS).
  // siblings: the tiles it can be sorted among. inFav: it is drawn in the favorites section.
  function tileEl(t, siblings, inFav = false) {
    const li = linkInfo(t);
    const editable = state.editMode && canEdit(t);
    const sortable = state.editMode && (inFav || editable);
    const off = li.unavailable && !state.editMode;
    const target = t.new_tab ? '_blank' : null;
    const rel = t.new_tab ? 'noopener noreferrer' : null;
    const fk = (role) => ({ fk: `${inFav ? 'fav-' : ''}${role}:${t.id}` });
    const el = h('li', {
      class: 'tile' + (off ? ' unavailable' : '') + (editable ? ' editable' : '') + (sortable ? ' sortable' : ''),
      style: /^#[0-9a-f]{6}$/i.test(t.color) ? { '--accent': t.color, '--on-tile': textOn(t.color) } : null,
      dataset: { id: t.id },
    });
    if (sortable) {
      el.draggable = true;
      wireDrag(el, inFav);
    }
    if (editable) el.append(h('span', { class: 'edit-mark', 'aria-hidden': 'true' }, '✎'));
    el.append(logoEl(t));

    let name = t.title;
    if (editable) {
      name = h('button', { class: 'open', type: 'button', dataset: fk('open'), onclick: () => openTileEditor(t) },
        t.title, h('span', { class: 'sr-only' }, ' bearbeiten'));
    } else if (!off && !state.editMode) {
      name = h('a', { class: 'open', href: li.url, target, rel, dataset: fk('open') },
        t.title, t.new_tab ? h('span', { class: 'sr-only' }, ' (neuer Tab)') : null);
    }
    el.append(h('div', { class: 'text' },
      h('div', { class: 'name' }, name),
      t.description ? h('div', { class: 'desc' }, t.description) : null));
    if (off) el.append(h('div', { class: 'note' }, 'Nur im Heimnetz'));

    if (li.hasI && li.hasE) {
      const about = h('span', { class: 'sr-only' }, `: ${t.title}`);
      const chip = (kind, label, url, inactive) => inactive || state.editMode
        ? h('span', { class: 'chip' + (inactive ? ' off' : ''), title: inactive ? 'Nur im Heimnetz erreichbar' : url },
            label, inactive ? h('span', { class: 'sr-only' }, ' (nur im Heimnetz erreichbar)') : null)
        : h('a', { class: 'chip' + (li.kind === kind ? ' active' : ''), href: url, target, rel, title: url, dataset: fk(kind) },
            label, about.cloneNode(true));
      el.append(h('div', { class: 'links' },
        chip('internal', 'Intern', t.internal_url, li.internalOff),
        chip('external', 'Extern', t.external_url, false)));
    }
    if (t.owner_id !== null) el.append(h('span', { class: 'badge' }, 'Meine'));
    if (state.data.user && !state.editMode) {
      const fav = isFav(t);
      el.append(h('button', {
        class: 'star' + (fav ? ' on' : ''), type: 'button', dataset: fk('star'),
        title: fav ? 'Aus Favoriten entfernen' : 'Zu Favoriten hinzufügen',
        'aria-label': `Favorit: ${t.title}`, 'aria-pressed': String(fav),
        onclick: () => toggleFav(t),
      }, fav ? '★' : '☆'));
    }
    if (sortable) {
      const i = siblings.indexOf(t);
      const list = display.get('view') === 'list';
      const move = (role, step, label, icon) => h('button', {
        type: 'button', title: label, 'aria-label': `${t.title} ${label}`, dataset: fk(role),
        disabled: !siblings[i + step], onclick: () => moveTile(t, step, siblings, inFav),
      }, icon);
      el.append(h('div', { class: 'move' },
        move('up', -1, 'nach vorne', list ? '▲' : '◀'),
        move('down', 1, 'nach hinten', list ? '▼' : '▶')));
    }
    return el;
  }

  function matches(t, q) {
    if (!q) return true;
    return [t.title, t.description, t.category, t.internal_url, t.external_url]
      .some((s) => (s || '').toLowerCase().includes(q));
  }

  function groupByCategory(tiles) {
    const groups = new Map();
    for (const t of tiles) {
      const name = t.category || (t.owner_id !== null ? 'Meine Kacheln' : 'Anwendungen');
      if (!groups.has(name)) groups.set(name, []);
      groups.get(name).push(t);
    }
    return groups;
  }

  function gridEl(tiles, inFav = false) {
    const siblings = inFav ? tiles : tiles.filter(canEdit);
    // role=list: Safari drops the list meaning when the bullets are hidden.
    return h('ul', { class: 'grid', role: 'list' }, tiles.map((t) => tileEl(t, siblings, inFav)));
  }

  // Which list sections are folded, per browser.
  const FOLD_KEY = 'azulejo.folded';
  const folded = new Set((localStorage.getItem(FOLD_KEY) || '').split(',').filter(Boolean));

  // List view: a heading with a button that folds the section.
  function foldEl(key, label, count, searching, body) {
    const open = searching || !folded.has(key);
    const box = h('div', { id: `fold-${key}`, hidden: !open }, body);
    const btn = h('button', {
      type: 'button', class: 'fold', 'aria-expanded': String(open), 'aria-controls': box.id, dataset: { fk: `fold:${key}` },
      onclick: () => {
        box.hidden = !box.hidden;
        btn.setAttribute('aria-expanded', String(!box.hidden));
        if (searching) return;
        if (box.hidden) folded.add(key); else folded.delete(key);
        localStorage.setItem(FOLD_KEY, [...folded].join(','));
      },
    }, label, h('span', { class: 'count' }, h('span', { class: 'sr-only' }, ', Einträge: '), count));
    return h('section', { class: 'section' }, h('h2', {}, btn), box);
  }

  function renderTiles() {
    keepFocus($('#tiles'), drawTiles, () => $('#tiles .open') || $('#content'));
  }

  function drawTiles() {
    const root = $('#tiles');
    root.replaceChildren();
    const q = $('#search').value.trim().toLowerCase();
    const tiles = state.data.tiles.filter((t) => matches(t, q));
    const byId = new Map(tiles.map((t) => [t.id, t]));
    const favs = (state.data.favorites || []).map((id) => byId.get(id)).filter(Boolean);
    if (display.get('view') === 'list') {
      if (favs.length) root.append(foldEl('fav', 'Favoriten', favs.length, !!q, gridEl(favs, true)));
      const parts = [
        ['shared', 'Freigegeben', tiles.filter((t) => t.owner_id === null)],
        ['own', 'Eigene', tiles.filter((t) => t.owner_id !== null)],
      ];
      for (const [key, label, list] of parts) {
        if (!list.length) continue;
        const groups = groupByCategory(list);
        const body = [...groups].map(([name, items]) => [
          groups.size > 1 || items[0].category ? h('h3', {}, name) : null, gridEl(items)]);
        root.append(foldEl(key, label, list.length, !!q, body.flat()));
      }
    } else {
      if (favs.length) {
        root.append(h('section', { class: 'section fav' },
          h('h2', {}, h('span', { 'aria-hidden': 'true' }, '★ '), 'Favoriten'), gridEl(favs, true)));
      }
      for (const [name, list] of groupByCategory(tiles)) {
        root.append(h('section', { class: 'section' }, h('h2', {}, name), gridEl(list)));
      }
    }
    const empty = $('#empty');
    empty.hidden = tiles.length > 0;
    if (!tiles.length) {
      empty.textContent = q ? 'Keine Kachel passt zur Suche.'
        : state.data.user ? 'Noch keine Kacheln. Über das Menü kannst du welche hinzufügen.'
        : 'Noch keine freigegebenen Kacheln. Melde dich an, um mehr zu sehen.';
    }
    // categories for the editor
    const cats = [...new Set(state.data.tiles.map((t) => t.category).filter(Boolean))].sort();
    $('#categories').replaceChildren(...cats.map((c) => h('option', { value: c })));
  }

  // "Herr Dr. Max Muster" -> "MM"
  function initials(name) {
    const words = name.split(/\s+/).filter((w) => /^[\p{L}\p{N}]/u.test(w));
    const names = words.filter((w) => !/^(herr|frau|mr|mrs|ms|dr|prof|dipl|ing)\.?$/i.test(w) && !/^dipl\.?-/i.test(w));
    const list = names.length ? names : words;
    const picked = list.length > 1 ? [list[0], list[list.length - 1]] : list;
    return picked.map((w) => [...w][0].toUpperCase()).join('') || '?';
  }

  // Profile picture from SSO, or the initials if there is none or it fails to load.
  function drawAvatar(el, name, hash) {
    el.replaceChildren(hash
      ? h('img', { src: `/api/avatar/${hash}`, alt: '', onerror: () => { el.textContent = initials(name); } })
      : initials(name));
  }

  function renderUser() {
    const u = state.data.user;
    $('#login-btn').hidden = !!u;
    $('#user-menu').hidden = !u;
    $$('.admin-only').forEach((el) => { el.hidden = !(u && u.is_admin); });
    $$('[data-backup-failed]').forEach((el) => { el.hidden = !state.data.backup_failed; });
    if (u) {
      const name = u.display_name || u.username;
      $('#user-name').textContent = name;
      drawAvatar($('#user-avatar'), name, u.avatar);
    } else {
      state.editMode = false;
    }
    $('#edit-bar').hidden = !state.editMode;
  }

  async function load() {
    state.data = await api('GET', '/api/state');
    document.title = state.data.title;
    $('#site-title').textContent = state.data.title;
    $('#version').textContent = state.data.version;
    renderNet();
    renderUser();
    if (state.view === 'admin' && !(state.data.user && state.data.user.is_admin)) state.view = 'tiles';
    showView();
    renderTiles();
  }

  function showView() {
    $('#main').hidden = state.view !== 'tiles';
    $('#admin').hidden = state.view !== 'admin';
    $('.search').style.visibility = state.view === 'tiles' ? '' : 'hidden';
  }

  $('#search').addEventListener('input', () => {
    renderTiles();
    clearTimeout(announce.timer);
    announce.timer = setTimeout(() => {
      const ids = new Set($$('#tiles .tile').map((x) => x.dataset.id));
      announce($('#search').value.trim() && ids.size ? `${ids.size} Treffer` : $('#empty').hidden ? '' : $('#empty').textContent);
    }, 600);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === '/' && document.activeElement.tagName !== 'INPUT' && !$('dialog[open]')) {
      e.preventDefault();
      (state.view === 'admin' ? $('.tab:not([hidden]) .filters [name=q]') : $('#search')).focus();
    }
  });

  // ---------- drag to reorder ----------
  let dragEl = null;
  function wireDrag(el, inFav) {
    el.addEventListener('dragstart', (e) => {
      dragEl = el;
      el.classList.add('dragging');
      e.dataTransfer.effectAllowed = 'move';
    });
    el.addEventListener('dragend', () => {
      el.classList.remove('dragging');
      $$('.drop-target').forEach((x) => x.classList.remove('drop-target'));
      dragEl = null;
    });
    el.addEventListener('dragover', (e) => {
      if (!dragEl || dragEl === el || dragEl.parentNode !== el.parentNode) return;
      e.preventDefault();
      el.classList.add('drop-target');
    });
    el.addEventListener('dragleave', () => el.classList.remove('drop-target'));
    el.addEventListener('drop', async (e) => {
      e.preventDefault();
      el.classList.remove('drop-target');
      if (!dragEl || dragEl === el || dragEl.parentNode !== el.parentNode) return;
      const kids = [...el.parentNode.children];
      const after = kids.indexOf(dragEl) < kids.indexOf(el);
      await reorder(Number(dragEl.dataset.id), Number(el.dataset.id), after, inFav);
    });
  }

  // ---------- dialogs ----------
  document.addEventListener('click', (e) => {
    const c = e.target.closest('[data-close]');
    if (c) c.closest('dialog').close();
  });

  // user menu
  const toggleMenu = disclosure($('#user-btn'), $('#user-menu-list'));
  $('#user-menu-list').addEventListener('click', () => {
    toggleMenu(false);
    $('#user-btn').focus(); // dialogs give the focus back to it when they close
  });

  document.addEventListener('click', async (e) => {
    const b = e.target.closest('[data-action]');
    if (!b) return;
    const act = b.dataset.action;
    switch (act) {
      case 'add-tile': openTileEditor(null); break;
      case 'edit-mode':
        state.view = 'tiles'; state.editMode = true; showView(); renderUser(); renderTiles(); $('#edit-bar').focus(); break;
      case 'edit-done': state.editMode = false; renderUser(); renderTiles(); $('#user-btn').focus(); break;
      case 'admin': state.view = 'admin'; state.editMode = false; renderUser(); showView(); $('#admin-title').focus(); loadAdmin(); break;
      case 'admin-close': state.view = 'tiles'; showView(); $('#user-btn').focus(); load(); break;
      case 'password': openPassword(); break;
      case 'logout':
        await api('POST', '/api/logout');
        state.view = 'tiles';
        await load();
        $('#login-btn').focus();
        toast('Abgemeldet.');
        break;
      case 'user-new': openUserEditor(null); break;
      case 'group-new': openGroupEditor(null); break;
      case 'shared-new': openTileEditor(null, true); break;
      case 'backup-settings': openBackupSettings(); break;
      case 'backup-server': openBackupServer(); break;
      case 'backup-mail': openBackupMail(); break;
      case 'backup-import': openRestore(null); break;
    }
  });

  // login
  $('#login-btn').addEventListener('click', () => {
    const sso = state.data.sso;
    $('#sso-btn').hidden = !sso.enabled;
    $('#sso-sep').hidden = !sso.enabled;
    $('#sso-btn').textContent = `Mit ${sso.name} anmelden`;
    showErr($('#form-login'), '');
    $('#form-login').reset();
    $('#dlg-login').showModal();
  });
  $('#form-login').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    try {
      await api('POST', '/api/login', { username: f.username.value, password: f.password.value });
      $('#dlg-login').close();
      await load();
      $('#user-btn').focus();
    } catch (err) { showErr(f, err.message); }
  });

  // password
  function openPassword() {
    const f = $('#form-password');
    f.reset();
    showErr(f, '');
    $('#pw-current-label').hidden = !state.data.user.has_password;
    $('#dlg-password').showModal();
  }
  $('#form-password').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    try {
      await api('POST', '/api/password', { current: f.current.value, new: f.new.value });
      $('#dlg-password').close();
      await load();
      toast('Passwort geändert.');
    } catch (err) { showErr(f, err.message); }
  });

  // ---------- tile editor ----------
  let editingTile = null;
  let tileIcon = '';

  function groupChecks(container, groups, selected) {
    container.replaceChildren(...groups.map((g) => h('label', { class: 'check' },
      h('input', { type: 'checkbox', value: g.id, checked: selected.includes(g.id) }), g.name)));
  }
  function checkedIds(container) {
    return $$('input:checked', container).map((i) => Number(i.value));
  }

  function setPreview() {
    const p = $('#logo-preview');
    p.replaceChildren(tileIcon ? h('img', { src: tileIcon, alt: '' }) : 'kein Logo');
  }

  function updateShareUI() {
    const f = $('#form-tile');
    const shared = f.shared.checked;
    $('#vis-box').hidden = !shared;
    $('#tile-groups').hidden = f.visibility.value !== 'groups';
  }

  function openTileEditor(t, shared = false) {
    const f = $('#form-tile');
    const u = state.data.user;
    editingTile = t;
    f.reset();
    showErr(f, '');
    $('#icon-results').replaceChildren();
    $('#icon-msg').textContent = '';
    $('#icon-q').value = '';
    $('#tile-dlg-title').textContent = t ? 'Kachel bearbeiten' : 'Neue Kachel';
    $('#tile-delete').hidden = !t;
    f.title.value = t ? t.title : '';
    f.category.value = t ? t.category : '';
    f.description.value = t ? t.description : '';
    f.internal_url.value = t ? t.internal_url : '';
    f.external_url.value = t ? t.external_url : '';
    f.preferred.value = t ? t.preferred : 'external';
    f.color.value = (t && t.color) || '#1d4f91';
    f.sort.value = t ? t.sort : 0;
    f.new_tab.checked = t ? t.new_tab : true;
    tileIcon = t ? t.icon : '';
    setPreview();
    const isShared = t ? t.owner_id === null : shared;
    $('#share-field').hidden = !u.is_admin;
    f.shared.checked = isShared;
    f.visibility.value = t ? t.visibility : 'public';
    groupChecks($('#tile-groups'), state.data.groups || [], t ? t.groups : []);
    updateShareUI();
    $('#dlg-tile').showModal();
    f.title.focus();
  }
  $('#tile-shared').addEventListener('change', updateShareUI);
  $('#form-tile').visibility.addEventListener('change', updateShareUI);

  $('#form-tile').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    const body = {
      title: f.title.value, category: f.category.value, description: f.description.value,
      internal_url: f.internal_url.value, external_url: f.external_url.value,
      preferred: f.preferred.value, icon: tileIcon, color: f.color.value === '#1d4f91' ? '' : f.color.value,
      sort: Number(f.sort.value) || 0, new_tab: f.new_tab.checked,
      shared: f.shared.checked, visibility: f.visibility.value, groups: checkedIds($('#tile-groups')),
    };
    try {
      if (editingTile) await api('PUT', `/api/tiles/${editingTile.id}`, body);
      else await api('POST', '/api/tiles', body);
      $('#dlg-tile').close();
      await load();
      if (state.view === 'admin') loadAdmin();
      toast('Gespeichert.');
    } catch (err) { showErr(f, err.message); }
  });

  $('#tile-delete').addEventListener('click', async () => {
    if (!editingTile) return;
    const f = $('#form-tile');
    const btn = $('#tile-delete');
    if (btn.dataset.confirm !== '1') {
      btn.dataset.confirm = '1';
      btn.textContent = 'Wirklich löschen?';
      setTimeout(() => { btn.dataset.confirm = ''; btn.textContent = 'Löschen'; }, 4000);
      return;
    }
    btn.dataset.confirm = '';
    btn.textContent = 'Löschen';
    try {
      await api('DELETE', `/api/tiles/${editingTile.id}`);
      $('#dlg-tile').close();
      await load();
      if (state.view === 'admin') loadAdmin();
      toast('Kachel gelöscht.');
    } catch (err) { showErr(f, err.message); }
  });

  // icon search
  let iconTimer = null;
  $('#icon-q').addEventListener('input', (e) => {
    clearTimeout(iconTimer);
    const q = e.target.value.trim();
    iconTimer = setTimeout(() => searchIcons(q), 300);
  });
  $('#icon-q').addEventListener('keydown', (e) => { if (e.key === 'Enter') e.preventDefault(); });

  async function searchIcons(q) {
    const box = $('#icon-results');
    if (q.length < 2) { box.replaceChildren(); return; }
    $('#icon-msg').textContent = 'Suche…';
    try {
      const hits = await api('GET', `/api/icons/search?q=${encodeURIComponent(q)}`);
      $('#icon-msg').textContent = hits.length ? 'Logo anklicken zum Übernehmen.' : 'Nichts gefunden.';
      box.replaceChildren(...hits.map((hit) => h('button', {
        type: 'button', title: hit.name,
        onclick: () => pickIcon({ name: hit.file }),
      }, h('img', { src: hit.preview, alt: '', loading: 'lazy' }), h('span', {}, hit.name))));
    } catch (err) { $('#icon-msg').textContent = err.message; }
  }

  async function pickIcon(body) {
    $('#icon-msg').textContent = 'Lade Logo…';
    try {
      const res = await api('POST', '/api/icons/fetch', body);
      tileIcon = res.icon;
      setPreview();
      $('#icon-msg').textContent = 'Logo übernommen.';
    } catch (err) { $('#icon-msg').textContent = err.message; }
  }

  $('#icon-favicon').addEventListener('click', () => {
    const f = $('#form-tile');
    const site = (isInternal() && f.internal_url.value) || f.external_url.value || f.internal_url.value;
    if (!site) { $('#icon-msg').textContent = 'Erst eine Adresse eintragen.'; return; }
    pickIcon({ site: site.includes('://') ? site : 'http://' + site });
  });
  $('#icon-clear').addEventListener('click', () => { tileIcon = ''; setPreview(); });
  $('#icon-file').addEventListener('change', async (e) => {
    const file = e.target.files[0];
    if (!file) return;
    const fd = new FormData();
    fd.append('file', file);
    $('#icon-msg').textContent = 'Lade hoch…';
    try {
      const res = await api('POST', '/api/icons/upload', fd);
      tileIcon = res.icon;
      setPreview();
      $('#icon-msg').textContent = 'Logo hochgeladen.';
    } catch (err) { $('#icon-msg').textContent = err.message; }
    e.target.value = '';
  });

  // ---------- admin ----------
  const tabs = $$('.tabs button');
  function selectTab(b) {
    for (const x of tabs) {
      x.classList.toggle('active', x === b);
      x.setAttribute('aria-selected', String(x === b));
      x.tabIndex = x === b ? 0 : -1;
      $('#tab-' + x.dataset.tab).hidden = x !== b;
    }
  }
  tabs.forEach((b, i) => {
    b.addEventListener('click', () => selectTab(b));
    b.addEventListener('keydown', (e) => {
      const to = { ArrowRight: i + 1, ArrowLeft: i - 1 + tabs.length, Home: 0, End: tabs.length - 1 }[e.key];
      if (to === undefined) return;
      e.preventDefault();
      const next = tabs[to % tabs.length];
      selectTab(next);
      next.focus();
    });
  });

  async function loadAdmin() {
    try {
      const [users, tiles, backup] = await Promise.all(
        [api('GET', '/api/admin/users'), api('GET', '/api/admin/tiles'), api('GET', '/api/admin/backups')]);
      state.users = users;
      state.backup = backup;
      state.adminTiles = tiles;
      const fresh = await api('GET', '/api/state');
      state.data.groups = fresh.groups;
      renderAdmin();
    } catch (err) { toast(err.message); return; }
    loadServerFiles(); // may take a while, the rest is already there
  }

  function groupName(id) {
    const g = (state.data.groups || []).find((x) => x.id === id);
    return g ? g.name : '?';
  }

  // Button of a table row, named after the row for screen readers.
  function rowButton(kind, item, title, open, label = 'Bearbeiten') {
    return h('td', { class: 'r' }, h('button', {
      class: 'btn small', type: 'button', 'aria-label': `${label}: ${title}`, dataset: { fk: `${kind}:${item.id}` },
      onclick: () => open(item),
    }, label));
  }

  function renderAdmin() {
    keepFocus($('#admin'), drawAdmin, () => $('.tabs button.active'));
  }

  const collator = new Intl.Collator('de', { numeric: true, sensitivity: 'base' });
  const KINDS = { auto: 'automatisch', manual: 'manuell', safety: 'vor Wiederherstellung' };
  const VISIBLE = { public: 'Alle', users: 'Angemeldete' };
  const sourceName = (u) => (u.source === 'oidc' ? 'SSO' : u.sso_linked ? 'lokal + SSO' : 'lokal');
  const urlKinds = (t) => [t.internal_url ? 'intern' : null, t.external_url ? 'extern' : null].filter(Boolean).join(' + ');
  const tileGroupNames = (t) => (t.visibility === 'groups' ? t.groups.map(groupName) : []);
  const groupOptions = () => (state.data.groups || []).map((g) => [`g${g.id}`, g.name]);
  const inGroup = (groups, v) => (v === 'none' ? !groups.length : groups.includes(Number(v.slice(1))));

  // The three tables of the administration.
  //   text:    what the search field looks at
  //   filters: one test per <select>, called with the chosen value
  //   options: choices of a <select> that depend on the data
  //   sorts:   the value a column is sorted by
  //   sort:    the order at the start, null keeps the order of the portal
  const adminLists = {
    users: {
      items: () => state.users,
      text: (u) => [u.username, u.display_name, u.email, ...(u.group_names || [])],
      filters: {
        source: (u, v) => sourceName(u) === v,
        group: (u, v) => inGroup(u.groups || [], v),
        role: (u, v) => u.is_admin === (v === 'admin'),
        status: (u, v) => u.disabled === (v === 'disabled'),
      },
      options: { group: () => [...groupOptions(), ['none', 'ohne Gruppe']] },
      sorts: {
        username: (u) => u.username,
        name: (u) => u.display_name || u.email,
        source: sourceName,
        groups: (u) => (u.group_names || []).join(', '),
        role: (u) => (u.is_admin ? 'Admin' : 'Benutzer'),
      },
      sort: { key: 'username', desc: false },
      row: (u) => h('tr', {},
        h('td', {}, h('strong', {}, u.username), u.disabled ? h('span', { class: 'pill warn' }, 'gesperrt') : null),
        h('td', {}, u.display_name || '', u.email ? h('div', { class: 'hint' }, u.email) : null),
        h('td', {}, sourceName(u)),
        h('td', {}, (u.group_names || []).map((n) => h('span', { class: 'pill' }, n))),
        h('td', {}, u.is_admin ? 'Admin' : 'Benutzer'),
        rowButton('user', u, u.username, openUserEditor)),
    },
    groups: {
      items: () => state.data.groups || [],
      text: (g) => [g.name, g.description],
      filters: {},
      options: {},
      sorts: { name: (g) => g.name, description: (g) => g.description },
      sort: { key: 'name', desc: false },
      row: (g) => h('tr', {},
        h('td', {}, h('strong', {}, g.name)),
        h('td', {}, g.description),
        rowButton('group', g, g.name, openGroupEditor)),
    },
    shared: {
      items: () => state.adminTiles,
      text: (t) => [t.title, t.description, t.category, t.internal_url, t.external_url, ...tileGroupNames(t)],
      filters: {
        category: (t, v) => (v === 'none' ? !t.category : t.category === v.slice(1)),
        visible: (t, v) => (v in VISIBLE ? t.visibility === v : t.visibility === 'groups' && inGroup(t.groups, v)),
        urls: (t, v) => urlKinds(t) === v,
      },
      options: {
        // "=" keeps a category that is called "none" apart from "ohne Kategorie".
        category: () => [...new Set(state.adminTiles.map((t) => t.category).filter(Boolean))]
          .sort(collator.compare).map((c) => [`=${c}`, c]).concat([['none', 'ohne Kategorie']]),
        visible: () => [['public', 'Alle, auch ohne Anmeldung'], ['users', 'Alle Angemeldeten'],
          ...groupOptions().map(([v, name]) => [v, `Gruppe: ${name}`]), ['none', 'keine Gruppe']],
      },
      sorts: {
        title: (t) => t.title,
        category: (t) => t.category,
        visible: (t) => VISIBLE[t.visibility] || tileGroupNames(t).sort(collator.compare).join(', '),
        urls: urlKinds,
      },
      sort: null,
      row: (t) => h('tr', {},
        h('td', {}, t.icon ? h('img', { class: 'mini-logo', src: t.icon, alt: '' }) : null, h('strong', {}, t.title)),
        h('td', {}, t.category),
        h('td', {}, t.visibility === 'groups'
          ? (t.groups.length ? tileGroupNames(t).map((n) => h('span', { class: 'pill' }, n)) : h('span', { class: 'pill warn' }, 'keine Gruppe'))
          : VISIBLE[t.visibility]),
        h('td', {}, urlKinds(t)),
        rowButton('tile', t, t.title, (x) => openTileEditor(x))),
    },
    backups: {
      items: allBackups,
      text: (b) => [when(b.created), b.name],
      filters: { kind: (b, v) => b.kind === v, place: (b, v) => b[v] },
      options: {},
      sorts: { created: (b) => b.name, kind: (b) => KINDS[b.kind], place: placeNames, size: (b) => String(b.size) },
      sort: { key: 'created', desc: true },
      row: (b) => h('tr', {},
        h('td', {}, h('strong', {}, when(b.created))),
        h('td', {}, KINDS[b.kind], b.encrypted ? h('span', { class: 'pill' }, 'verschlüsselt') : null),
        h('td', {}, b.local ? h('span', { class: 'pill' }, 'lokal') : null, b.server ? h('span', { class: 'pill' }, 'Server') : null),
        h('td', {}, fileSize(b.size)),
        rowButton('backup', { ...b, id: b.name }, when(b.created), openBackupDialog, 'Öffnen')),
    },
  };

  // Sorts by a column. Empty values always come last.
  function sortItems(items, value, desc) {
    return [...items].sort((a, b) => {
      const x = value(a) || '', y = value(b) || '';
      if (!x || !y) return (x ? 0 : 1) - (y ? 0 : 1);
      return collator.compare(x, y) * (desc ? -1 : 1);
    });
  }

  function drawAdmin() {
    drawBackupStatus();
    for (const [name, list] of Object.entries(adminLists)) {
      for (const [field, options] of Object.entries(list.options)) {
        const sel = $(`select[name=${field}]`, list.bar);
        const chosen = sel.value;
        sel.replaceChildren(sel.options[0], ...options().map(([value, label]) => h('option', { value }, label)));
        sel.value = chosen;
        if (sel.selectedIndex < 0) sel.value = ''; // the chosen group or category is gone
      }
      drawList(name);
    }
  }

  function drawList(name) {
    const list = adminLists[name];
    const words = list.bar.querySelector('[name=q]').value.toLowerCase().split(/\s+/).filter(Boolean);
    const chosen = $$('select', list.bar).filter((s) => s.value);
    const all = list.items();
    let items = all.filter((x) => {
      const text = list.text(x).join('\n').toLowerCase();
      return words.every((w) => text.includes(w)) && chosen.every((s) => list.filters[s.name](x, s.value));
    });
    const { order } = list;
    if (order) items = sortItems(items, list.sorts[order.key], order.desc);

    for (const btn of $$('.sort', list.table)) {
      const on = order && order.key === btn.dataset.sort;
      if (on) btn.closest('th').setAttribute('aria-sort', order.desc ? 'descending' : 'ascending');
      else btn.closest('th').removeAttribute('aria-sort');
    }
    $('tbody', list.table).replaceChildren(...(items.length ? items.map(list.row)
      : [h('tr', {}, h('td', { class: 'none', colspan: $$('th', list.table).length },
          all.length ? 'Nichts passt zum Filter.' : 'Noch keine Einträge.'))]));
    const filtered = words.length || chosen.length;
    list.count = filtered ? `${items.length} von ${all.length}` : `${all.length} ${all.length === 1 ? 'Eintrag' : 'Einträge'}`;
    $('.count', list.bar).textContent = list.count;
    $('[data-reset]', list.bar).hidden = !filtered && order === list.sort;
  }

  for (const [name, list] of Object.entries(adminLists)) {
    list.bar = $(`.filters[data-list=${name}]`);
    list.table = $(`#tab-${name} table`);
    list.order = list.sort;
    list.bar.addEventListener('input', () => {
      drawList(name);
      clearTimeout(announce.timer);
      announce.timer = setTimeout(() => announce(list.count), 600);
    });
    $('[data-reset]', list.bar).addEventListener('click', () => {
      for (const el of $$('input, select', list.bar)) el.value = '';
      list.order = list.sort;
      drawList(name);
      $('[name=q]', list.bar).focus();
      announce(list.count);
    });
    $('thead', list.table).addEventListener('click', (e) => {
      const btn = e.target.closest('.sort');
      if (!btn) return;
      const key = btn.dataset.sort;
      list.order = { key, desc: !!list.order && list.order.key === key && !list.order.desc };
      drawList(name);
    });
  }

  let editingUser = null;
  function openUserEditor(u) {
    const f = $('#form-user');
    editingUser = u;
    f.reset();
    showErr(f, '');
    $('#user-dlg-title').textContent = u ? 'Benutzer bearbeiten' : 'Neuer Benutzer';
    f.username.value = u ? u.username : '';
    f.username.disabled = !!u;
    f.display_name.value = u ? u.display_name : '';
    f.email.value = u ? u.email : '';
    f.is_admin.checked = u ? u.is_admin : false;
    f.disabled.checked = u ? u.disabled : false;
    f.password.required = !u;
    $('#user-pw-label').textContent = u ? 'Neues Passwort (leer = unverändert)' : 'Passwort';
    $('#user-delete').hidden = !u || u.id === state.data.user.id;
    groupChecks($('#user-groups'), state.data.groups || [], u ? u.groups : []);
    $('#dlg-user').showModal();
  }
  $('#form-user').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    const body = {
      username: f.username.value, display_name: f.display_name.value, email: f.email.value,
      password: f.password.value, is_admin: f.is_admin.checked, disabled: f.disabled.checked,
      groups: checkedIds($('#user-groups')),
    };
    try {
      if (editingUser) await api('PUT', `/api/admin/users/${editingUser.id}`, body);
      else await api('POST', '/api/admin/users', body);
      $('#dlg-user').close();
      await loadAdmin();
      await load();
      toast('Gespeichert.');
    } catch (err) { showErr(f, err.message); }
  });
  confirmButton('#user-delete', async () => {
    await api('DELETE', `/api/admin/users/${editingUser.id}`);
    $('#dlg-user').close();
    await loadAdmin();
    toast('Benutzer gelöscht.');
  }, '#form-user');

  let editingGroup = null;
  function openGroupEditor(g) {
    const f = $('#form-group');
    editingGroup = g;
    f.reset();
    showErr(f, '');
    f.name.value = g ? g.name : '';
    f.description.value = g ? g.description : '';
    $('#group-delete').hidden = !g;
    $('#dlg-group').showModal();
  }
  $('#form-group').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    const body = { name: f.name.value, description: f.description.value };
    try {
      if (editingGroup) await api('PUT', `/api/admin/groups/${editingGroup.id}`, body);
      else await api('POST', '/api/admin/groups', body);
      $('#dlg-group').close();
      await loadAdmin();
      toast('Gespeichert.');
    } catch (err) { showErr(f, err.message); }
  });
  confirmButton('#group-delete', async () => {
    await api('DELETE', `/api/admin/groups/${editingGroup.id}`);
    $('#dlg-group').close();
    await loadAdmin();
    toast('Gruppe gelöscht.');
  }, '#form-group');

  // Two-step delete without a browser confirm() dialog.
  function confirmButton(sel, action, formSel) {
    const btn = $(sel);
    const label = btn.textContent;
    btn.addEventListener('click', async () => {
      if (btn.dataset.confirm !== '1') {
        btn.dataset.confirm = '1';
        btn.textContent = 'Wirklich löschen?';
        setTimeout(() => { btn.dataset.confirm = ''; btn.textContent = label; }, 4000);
        return;
      }
      btn.dataset.confirm = '';
      btn.textContent = label;
      try { await action(); } catch (err) { showErr($(formSel), err.message); }
    });
  }

  // ---------- backups ----------
  // Function declarations, because the table definitions above use them.
  function when(iso) { return new Date(iso).toLocaleString('de', { dateStyle: 'medium', timeStyle: 'short' }); }
  function fileSize(n) {
    const [value, unit] = n < 1e6 ? [n / 1e3, 'kB'] : [n / 1e6, 'MB'];
    return `${value.toLocaleString('de', { maximumFractionDigits: 1 })} ${unit}`;
  }
  function placeNames(b) { return [b.local && 'lokal', b.server && 'Server'].filter(Boolean).join(' + '); }

  // Local backups and those on the server in one list; the name is the key.
  function allBackups() {
    const byName = new Map();
    for (const b of (state.backup ? state.backup.files : [])) byName.set(b.name, { ...b, local: true, server: false });
    for (const b of state.serverFiles) byName.set(b.name, { local: false, ...b, ...byName.get(b.name), server: true });
    return [...byName.values()];
  }

  async function loadBackups() {
    state.backup = await api('GET', '/api/admin/backups');
    renderAdmin();
    await load(); // the warning in the menu
  }

  async function loadServerFiles() {
    state.serverError = '';
    if (!state.backup.server.enabled) state.serverFiles = [];
    else {
      try {
        state.serverFiles = await api('GET', '/api/admin/backups/server/files');
      } catch (err) { state.serverFiles = []; state.serverError = err.message; }
    }
    renderAdmin();
  }

  // Disables a button while its action runs. The label says what happens.
  async function busy(btn, label, action) {
    const old = btn.textContent;
    btn.disabled = true;
    btn.textContent = label;
    announce(label);
    try { return await action(); } finally {
      btn.disabled = false;
      if (btn.textContent === label) btn.textContent = old;
    }
  }

  function drawBackupStatus() {
    const b = state.backup;
    if (!b) return;
    const st = b.state;
    const bad = (msg) => h('div', { class: 'bad' }, msg);
    const problem = state.serverError || st.upload_error;
    const rows = [
      ['Letzte Sicherung', [st.last_ok ? when(st.last_ok) : 'noch keine', st.error ? bad(`Fehlgeschlagen: ${st.error}`) : null]],
      ['Nächste Sicherung', b.next ? when(b.next) : 'Automatik ausgeschaltet'],
      ['Sicherungsserver', !b.server.enabled ? 'nicht eingerichtet'
        : [`${b.server.host}: `, st.upload_ok ? `zuletzt übertragen ${when(st.upload_ok)}` : 'noch nichts übertragen',
          st.pending && st.pending.length ? `, ${st.pending.length} noch offen (neuer Versuch stündlich)` : null,
          problem ? bad(problem) : null]],
      ['E-Mail bei Fehlern', !b.mail.enabled ? 'nicht eingerichtet'
        : [`an ${b.mail.to}`, st.mail_error ? bad(`Versand fehlgeschlagen: ${st.mail_error}`) : null]],
    ];
    let tip = '';
    if (!b.server.enabled) tip = 'Die Sicherungen liegen nur auf diesem Gerät. Gegen einen Defekt des Datenträgers hilft erst eine Kopie auf einem Server oder ein Download.';
    else if (!b.encrypt) tip = 'Die Sicherungen sind nicht verschlüsselt. Sie enthalten Benutzerdaten und Passwort-Hashes.';
    $('#backup-status').replaceChildren(
      h('dl', {}, rows.map(([k, v]) => [h('dt', {}, k), h('dd', {}, v)]).flat()),
      tip ? h('p', { class: 'hint' }, tip) : '');
  }

  $('#backup-now').addEventListener('click', async (e) => {
    try {
      const res = await busy(e.target, 'Sichere…', () => api('POST', '/api/admin/backups'));
      toast(res.upload_error ? `Lokal gesichert, aber nicht auf dem Server: ${res.upload_error}` : 'Sicherung erstellt und geprüft.', res.upload_error ? 10000 : 5000);
    } catch (err) { toast(err.message, 10000); }
    e.target.focus();
    await loadAdmin();
    await load();
  });

  // one backup
  let backup = null;
  const backupURL = (b) => `/api/admin/backups/files/${encodeURIComponent(b.name)}`;
  function openBackupDialog(b) {
    backup = b;
    showErr($('#form-backup'), '');
    $('#backup-title').textContent = `Sicherung vom ${when(b.created)}`;
    $('#backup-info').textContent = [KINDS[b.kind], placeNames(b), fileSize(b.size), b.encrypted ? 'verschlüsselt' : 'nicht verschlüsselt'].join(' · ');
    $('#backup-file').textContent = b.name;
    $('#backup-download').href = backupURL(b);
    $('#backup-upload').hidden = b.server || !b.local || !state.backup.server.enabled;
    $('#backup-delete-local').hidden = !b.local;
    $('#backup-delete-server').hidden = !b.server;
    $('#dlg-backup').showModal();
  }
  $('#backup-restore').addEventListener('click', () => { $('#dlg-backup').close(); openRestore(backup); });
  $('#backup-upload').addEventListener('click', async (e) => {
    try {
      await busy(e.target, 'Übertrage…', () => api('POST', `${backupURL(backup)}/upload`));
      $('#dlg-backup').close();
      toast('Auf den Server kopiert.');
      await loadAdmin();
    } catch (err) { showErr($('#form-backup'), err.message); }
  });
  for (const where of ['local', 'server']) {
    confirmButton(`#backup-delete-${where}`, async () => {
      await api('DELETE', `${backupURL(backup)}?where=${where}`);
      $('#dlg-backup').close();
      toast('Sicherung gelöscht.');
      await loadAdmin();
    }, '#form-backup');
  }

  // Restore in two steps: open and check the backup, then confirm.
  let restore = { backup: null, token: '' };
  function openRestore(b) {
    const f = $('#form-restore');
    f.reset();
    showErr(f, '');
    restore = { backup: b, token: '' };
    $('#restore-title').textContent = b ? `Sicherung vom ${when(b.created)} wiederherstellen` : 'Sicherung importieren';
    $('#restore-file').hidden = !!b;
    f.file.required = !b;
    $('#restore-pass').hidden = true;
    $('#restore-summary').replaceChildren();
    $('#restore-go').textContent = 'Weiter';
    $('#dlg-restore').showModal();
    if (b) openForRestore();
  }

  async function openForRestore() {
    const f = $('#form-restore');
    const current = restore;
    showErr(f, '');
    try {
      const res = await busy($('#restore-go'), 'Prüfe…', () => {
        if (current.backup) return api('POST', '/api/admin/backups/open', { name: current.backup.name, passphrase: f.passphrase.value });
        const fd = new FormData();
        fd.append('passphrase', f.passphrase.value); // before the file, see handleImport
        fd.append('file', f.file.files[0]);
        return api('POST', '/api/admin/backups/import', fd);
      });
      if (restore !== current || !$('#dlg-restore').open) return;
      current.token = res.token;
      $('#restore-file').hidden = true;
      $('#restore-pass').hidden = true;
      const row = (label, key) => h('tr', {}, h('th', { scope: 'row' }, label), h('td', {}, res.current[key]), h('td', {}, res.backup[key]));
      $('#restore-summary').replaceChildren(
        h('p', {}, `Die Sicherung vom ${when(res.backup.created)} ist in Ordnung (Azulejo ${res.backup.version}).`),
        h('table', { class: 'compare' },
          h('thead', {}, h('tr', {}, h('td', {}), h('th', { scope: 'col' }, 'Jetzt'), h('th', { scope: 'col' }, 'Danach'))),
          h('tbody', {}, row('Benutzer', 'users'), row('Gruppen', 'groups'), row('Kacheln', 'tiles'))),
        h('p', {}, 'Alle Änderungen seit der Sicherung gehen verloren. Der jetzige Stand wird vorher automatisch gesichert.'),
        h('p', {}, 'Danach müssen sich alle neu anmelden. Es gelten die Passwörter aus der Sicherung.'));
      $('#restore-go').textContent = 'Jetzt wiederherstellen';
      $('#restore-go').focus();
    } catch (err) {
      if (restore !== current) return;
      const ask = err.code === 'passphrase';
      if (ask) $('#restore-pass').hidden = false;
      showErr(f, err.message);
      if (ask) f.passphrase.focus();
    }
  }

  $('#form-restore').addEventListener('submit', async (e) => {
    e.preventDefault();
    if ($('#restore-go').disabled) return;
    if (!restore.token) { openForRestore(); return; }
    try {
      await busy($('#restore-go'), 'Stelle wieder her…', () => api('POST', '/api/admin/backups/restore', { token: restore.token }));
      $('#dlg-restore').close();
      await load();
      $('#login-btn').focus();
      toast('Wiederhergestellt. Bitte neu anmelden.', 10000);
    } catch (err) { showErr(e.target, err.message); }
  });

  function setKeep(f, keep) { for (const k of ['daily', 'weekly', 'monthly']) f[k].value = keep[k]; }
  function getKeep(f) { return { daily: Number(f.daily.value), weekly: Number(f.weekly.value), monthly: Number(f.monthly.value) }; }

  // schedule, retention, encryption
  function updatePassUI() {
    const f = $('#form-backup-settings');
    const has = state.backup.has_passphrase;
    $('#backup-pass').hidden = !f.encrypt.checked;
    f.passphrase.required = f.encrypt.checked && !has;
    $('#backup-pass span').textContent = has ? 'Neue Passphrase (leer = unverändert)' : 'Passphrase (mindestens 12 Zeichen)';
  }
  function openBackupSettings() {
    const f = $('#form-backup-settings');
    const b = state.backup;
    if (!b) return;
    f.reset();
    showErr(f, '');
    f.enabled.checked = b.schedule.enabled;
    f.weekday.value = b.schedule.weekday;
    f.time.value = b.schedule.time;
    $('#backup-zone').textContent = `Uhrzeit des Servers, dort ist es gerade ${b.now} Uhr (${b.zone}).`;
    setKeep(f, b.keep);
    f.encrypt.checked = b.encrypt;
    updatePassUI();
    $('#dlg-backup-settings').showModal();
  }
  $('#form-backup-settings').encrypt.addEventListener('change', updatePassUI);
  $('#form-backup-settings').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    try {
      await api('PUT', '/api/admin/backups/settings', {
        schedule: { enabled: f.enabled.checked, weekday: Number(f.weekday.value), time: f.time.value },
        keep: getKeep(f), encrypt: f.encrypt.checked, passphrase: f.encrypt.checked ? f.passphrase.value : '',
      });
      $('#dlg-backup-settings').close();
      await loadBackups();
      toast('Gespeichert.');
    } catch (err) { showErr(f, err.message); }
  });

  // backup server
  function updateServerUI() {
    const f = $('#form-backup-server');
    const key = f.auth.value === 'key';
    $('#server-key').hidden = !key;
    $('#server-pass').hidden = key;
    $('#server-pass span').textContent = state.backup.has_password ? 'Passwort (leer = unverändert)' : 'Passwort';
    f.host.required = f.user.required = f.enabled.checked;
    $('#server-save').textContent = f.enabled.checked ? 'Speichern und testen' : 'Speichern';
  }
  function openBackupServer() {
    const f = $('#form-backup-server');
    if (!state.backup) return;
    const s = state.backup.server;
    f.reset();
    showErr(f, '');
    $('#server-fingerprint').hidden = true;
    for (const k of ['host', 'port', 'user', 'path', 'auth']) f[k].value = s[k];
    f.enabled.checked = s.enabled;
    f.public_key.value = state.backup.public_key;
    setKeep(f, s.keep);
    updateServerUI();
    $('#dlg-backup-server').showModal();
  }
  $('#form-backup-server').addEventListener('change', updateServerUI);
  $('#server-key-copy').addEventListener('click', async () => {
    const field = $('#form-backup-server').public_key;
    try {
      await navigator.clipboard.writeText(field.value); // only with https
      announce('Kopiert.');
      $('#server-key-copy').textContent = 'Kopiert';
      setTimeout(() => { $('#server-key-copy').textContent = 'Zeile kopieren'; }, 2000);
    } catch { field.focus(); field.select(); }
  });

  async function testServer(accept) {
    const f = $('#form-backup-server');
    const box = $('#server-fingerprint');
    box.hidden = true;
    const res = await api('POST', '/api/admin/backups/server/test', { accept });
    if (res.ok) {
      $('#dlg-backup-server').close();
      toast(`Verbindung in Ordnung. Sicherungen auf dem Server: ${res.files}`);
      await loadAdmin();
      return;
    }
    box.replaceChildren(
      h('p', {}, h('strong', {}, res.changed ? 'Achtung: Der Server zeigt einen anderen Schlüssel als bisher.' : 'Ist das dein Server?')),
      h('p', {}, res.changed
        ? 'Das ist normal, wenn der Server neu installiert wurde. Sonst könnte sich jemand dazwischengeschaltet haben.'
        : 'Vergleiche den Fingerabdruck einmal mit dem auf dem Server (ssh-keygen -lf /etc/ssh/ssh_host_…_key.pub).'),
      h('p', {}, h('code', {}, `${res.type} ${res.fingerprint}`)),
      h('button', {
        class: 'btn', type: 'button',
        onclick: async (e) => {
          try { await busy(e.target, 'Teste…', () => testServer(res.fingerprint)); } catch (err) { showErr(f, err.message); }
        },
      }, 'Ja, diesem Schlüssel vertrauen'));
    box.hidden = false;
    $('button', box).focus();
  }

  $('#form-backup-server').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    showErr(f, '');
    const enabled = f.enabled.checked;
    try {
      await busy($('#server-save'), enabled ? 'Teste…' : 'Speichere…', async () => {
        await api('PUT', '/api/admin/backups/server', {
          enabled, host: f.host.value, port: Number(f.port.value) || 22, user: f.user.value, path: f.path.value,
          auth: f.auth.value, password: f.auth.value === 'password' ? f.password.value : '', keep: getKeep(f),
        });
        await loadBackups();
        if (enabled) await testServer('');
        else { $('#dlg-backup-server').close(); await loadServerFiles(); toast('Gespeichert.'); }
      });
    } catch (err) { showErr(f, err.message); }
  });

  // email about failures
  function updateMailUI() {
    const f = $('#form-backup-mail');
    const on = f.enabled.checked;
    $('#mail-login').hidden = f.security.value === 'none';
    $('#mail-pass').textContent = state.backup.has_mail_pass ? 'Passwort (leer = unverändert)' : 'Passwort';
    f.to.required = f.from.required = f.host.required = on;
    $('#mail-save').textContent = on ? 'Speichern und testen' : 'Speichern';
  }
  function openBackupMail() {
    const f = $('#form-backup-mail');
    if (!state.backup) return;
    f.reset();
    showErr(f, '');
    for (const k of ['to', 'from', 'host', 'security', 'port', 'user']) f[k].value = state.backup.mail[k];
    f.enabled.checked = state.backup.mail.enabled;
    updateMailUI();
    $('#dlg-backup-mail').showModal();
  }
  $('#form-backup-mail').addEventListener('change', (e) => {
    const f = e.currentTarget;
    const usual = { starttls: '587', tls: '465', none: '25' };
    if (e.target === f.security && Object.values(usual).includes(f.port.value)) f.port.value = usual[f.security.value];
    updateMailUI();
  });
  $('#form-backup-mail').addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = e.target;
    showErr(f, '');
    const on = f.enabled.checked;
    const login = f.security.value !== 'none';
    try {
      await busy($('#mail-save'), on ? 'Sende Test-Mail…' : 'Speichere…', async () => {
        await api('PUT', '/api/admin/backups/mail', {
          enabled: on, to: f.to.value, from: f.from.value, host: f.host.value, port: Number(f.port.value), security: f.security.value,
          user: login ? f.user.value : '', password: login ? f.password.value : '',
        });
        await loadBackups();
        if (on) await api('POST', '/api/admin/backups/mail/test');
      });
      $('#dlg-backup-mail').close();
      toast(on ? 'Gespeichert. Die Test-Mail ist unterwegs.' : 'Gespeichert.');
    } catch (err) { showErr(f, err.message); }
  });

  // ---------- start ----------
  const params = new URLSearchParams(location.search);
  if (params.get('error')) {
    toast(params.get('error') === 'disabled' ? 'Dein Konto ist gesperrt.' : 'SSO-Anmeldung fehlgeschlagen. Details stehen im Log von Azulejo.', 6000);
    history.replaceState(null, '', '/');
  }
  load().catch((err) => toast(err.message));
  // Re-check the network when the page comes back (e.g. phone left Wi-Fi).
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible' && !$('dialog[open]')) load().catch(() => {});
  });
})();
