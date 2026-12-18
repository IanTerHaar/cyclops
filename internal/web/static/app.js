'use strict';

// ---------- constants ----------

const NAME_RE = /^[a-zA-Z0-9][a-zA-Z0-9_.-]+$/;
const MAX_NAME_LEN = 100;
const MAX_STOP_TIMEOUT = 3600;
const REFRESH_MS = 15000;        // normal auto-refresh
const REFRESH_RUNNING_MS = 2000; // while any schedule is running
const CHIP_LIMIT = 3;            // container names shown per row before "+N"
const MAX_TOASTS = 4;

// ---------- helpers ----------

const $ = (sel, root = document) => root.querySelector(sel);

let timezone = '';

class ApiError extends Error {
  constructor(message, status) {
    super(message);
    this.status = status;
  }
}

async function api(method, path, body) {
  const opts = { method, credentials: 'same-origin', headers: { 'X-Cyclops': '1' } };
  if (method !== 'GET') {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body ?? {});
  }
  let res;
  try {
    res = await fetch(path, opts);
  } catch {
    throw new ApiError('Could not reach Cyclops. Check that it is running and try again.', 0);
  }
  if (res.status === 401) {
    location.href = '/login';
    throw new ApiError('Your session has ended. Log in again.', 401);
  }
  if (res.status === 204) return null;
  const data = await res.json().catch(() => null);
  if (!res.ok) throw new ApiError(sentence((data && data.error) || `${res.status} ${res.statusText}`), res.status);
  return data;
}

// h builds an element. Text children are always inserted as text, never HTML.
function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'class') el.className = v;
    else if (k === 'checked' || k === 'disabled') el[k] = Boolean(v);
    else el.setAttribute(k, v === true ? '' : String(v));
  }
  for (const c of children.flat()) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : String(c));
  }
  return el;
}

function sentence(s) {
  s = String(s || '').trim();
  return s ? s[0].toUpperCase() + s.slice(1) : s;
}

function plural(n, word, many = `${word}s`) {
  return `${n} ${n === 1 ? word : many}`;
}

function fmt(t, opts) {
  const d = new Date(t);
  try {
    return new Intl.DateTimeFormat(undefined, timezone ? { ...opts, timeZone: timezone } : opts).format(d);
  } catch {
    return new Intl.DateTimeFormat(undefined, opts).format(d);
  }
}
const fmtTime = (t) => fmt(t, { dateStyle: 'medium', timeStyle: 'short' });
const fmtShort = (t) => fmt(t, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
const fmtLong = (t) => fmt(t, {
  weekday: 'short', day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit',
});

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' });
function fmtRelative(t) {
  const secs = (new Date(t) - Date.now()) / 1000;
  const abs = Math.abs(secs);
  if (abs < 45) return secs >= 0 ? 'in a moment' : 'just now';
  if (abs < 3600) return rtf.format(Math.round(secs / 60), 'minute');
  if (abs < 86400) return rtf.format(Math.round(secs / 3600), 'hour');
  return rtf.format(Math.round(secs / 86400), 'day');
}

function fmtAgo(ms) {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 10) return 'just now';
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.round(s / 60)} min ago`;
  return `${Math.round(s / 3600)} h ago`;
}

function fmtDuration(a, b) {
  const ms = new Date(b) - new Date(a);
  if (!(ms >= 0)) return '';
  if (ms < 1000) return `${ms} ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(1)} s`;
  return `${Math.floor(ms / 60000)} min ${Math.round((ms % 60000) / 1000)} s`;
}

function cleanName(s) {
  return s.trim().replace(/^\//, '');
}

function focusKey(key) {
  if (!key) return false;
  const el = document.querySelector(`[data-key="${CSS.escape(key)}"]`);
  if (!el || el.disabled) return false;
  el.focus();
  return true;
}

// busy marks a button as in flight for the length of fn, so a second
// click cannot send the request twice.
async function busy(button, fn) {
  if (button.disabled) return undefined;
  button.disabled = true;
  button.classList.add('is-busy');
  button.setAttribute('aria-busy', 'true');
  try {
    return await fn();
  } finally {
    button.disabled = false;
    button.classList.remove('is-busy');
    button.removeAttribute('aria-busy');
  }
}

// When a dialog closes, the browser returns focus to whatever opened it.
// The schedules table is re-rendered every few seconds, so that element
// may be gone by then; find its replacement by key instead.
function returnFocusOnClose(dialog) {
  const key = document.activeElement && document.activeElement.dataset
    ? document.activeElement.dataset.key : null;
  if (!key) return;
  dialog.addEventListener('close', () => {
    const a = document.activeElement;
    if (!a || a === document.body) focusKey(key);
  }, { once: true });
}

function closeOnBackdrop(dialog, canClose = () => true) {
  dialog.addEventListener('click', (e) => {
    if (e.target === dialog && canClose()) dialog.close();
  });
}

// ---------- toasts ----------

function toast(message, { error = false, info = false, title = null } = {}) {
  const region = $('#toasts');
  let timer = null;
  const el = h('div', { class: `toast${error ? ' error' : ''}${info ? ' info' : ''}` },
    h('span', { class: 'toast-text' }, title ? h('span', { class: 'toast-title' }, title) : null, message),
    h('button', { type: 'button', class: 'btn btn-ghost btn-icon btn-sm', 'aria-label': 'Dismiss', onclick: () => dismiss() }, '×'));
  const dismiss = () => { clearTimeout(timer); el.remove(); };
  // Errors stay until dismissed; everything else fades after a few seconds,
  // but not while the pointer or focus is on it.
  const arm = () => { if (!error) timer = setTimeout(dismiss, 5000); };
  const hold = () => clearTimeout(timer);
  el.addEventListener('mouseenter', hold);
  el.addEventListener('mouseleave', arm);
  el.addEventListener('focusin', hold);
  el.addEventListener('focusout', arm);
  region.append(el);
  while (region.children.length > MAX_TOASTS) region.firstElementChild.remove();
  arm();
}

// ---------- schedules table ----------

let schedules = [];
let loaded = false;     // at least one successful load
let lastLoadAt = 0;     // time of the last successful load
let loadFailed = false; // the most recent load failed
let loadSeq = 0;
let refreshTimer = null;
let pendingRender = false;
const busyKeys = new Set(); // "<id>:run", "<id>:toggle" while a request is in flight

async function loadSchedules() {
  const seq = ++loadSeq;
  const wasRunning = new Set(schedules.filter((s) => s.running).map((s) => s.id));
  try {
    const list = await api('GET', '/api/schedules');
    if (seq !== loadSeq) return;
    schedules = list;
    loaded = true;
    loadFailed = false;
    lastLoadAt = Date.now();
    setPageError(null);
    for (const s of schedules) {
      if (wasRunning.has(s.id) && !s.running && s.lastRun) announceFinished(s);
    }
  } catch (err) {
    if (seq !== loadSeq || err.status === 401) return;
    loadFailed = true;
    setPageError(err);
  }
  renderSchedules();
  renderUpdated();
  scheduleRefresh();
}

function announceFinished(s) {
  const r = s.lastRun;
  if (r.ok) toast(`Restarted ${plural(r.total, 'container')} in ${fmtDuration(r.startedAt, r.finishedAt)}.`, { title: `${s.name} finished` });
  else toast(`${r.failed} of ${plural(r.total, 'container')} failed to restart. Open the history for details.`, { error: true, title: `${s.name} finished with errors` });
}

function scheduleRefresh() {
  clearTimeout(refreshTimer);
  const delay = schedules.some((s) => s.running) ? REFRESH_RUNNING_MS : REFRESH_MS;
  refreshTimer = setTimeout(refresh, delay);
}

function refresh() {
  if (document.hidden) {
    scheduleRefresh();
    return;
  }
  loadSchedules();
  if (historyFor) renderHistory();
}

function setPageError(err) {
  const box = $('#error');
  if (!err) {
    box.hidden = true;
    return;
  }
  $('#error-text').textContent = loaded
    ? `Could not refresh the schedules. ${err.message} The list below may be out of date.`
    : `Could not load the schedules. ${err.message}`;
  box.hidden = false;
}

function renderUpdated() {
  const el = $('#updated');
  if (!lastLoadAt) {
    el.textContent = '';
    return;
  }
  const ago = fmtAgo(Date.now() - lastLoadAt);
  el.textContent = loadFailed ? `Last updated ${ago}` : `Updated ${ago}`;
  el.classList.toggle('stale', loadFailed);
  el.title = `Refreshes every ${REFRESH_MS / 1000} seconds`;
}

function renderSummary() {
  const el = $('#summary');
  if (!loaded) {
    el.textContent = loadFailed ? 'Schedules could not be loaded.' : 'Loading…';
    return;
  }
  if (schedules.length === 0) {
    el.textContent = 'Restart containers on cron schedules.';
    return;
  }
  const parts = [plural(schedules.length, 'schedule')];
  const paused = schedules.filter((s) => !s.enabled).length;
  const running = schedules.filter((s) => s.running).length;
  const failing = schedules.filter((s) => !s.running && s.lastRun && !s.lastRun.ok).length;
  if (paused) parts.push(`${paused} paused`);
  if (running) parts.push(`${running} running`);
  if (failing) parts.push(`${failing} failed last run`);
  el.textContent = parts.join(' · ');
}

function skeletonRows() {
  const cell = (...widths) => h('td', null, widths.map((w) => h('span', { class: `skeleton ${w}` })));
  return [1, 2, 3].map(() => h('tr', { class: 'skeleton-row', 'aria-hidden': 'true' },
    cell('w-60'), cell('w-80', 'w-40'), cell('w-60'), cell('w-40'), cell('w-40'), cell('w-60')));
}

function renderSchedules() {
  // Don't pull the row menu out from under the user; render when it closes.
  if (menuTrigger) {
    pendingRender = true;
    return;
  }
  const tbody = $('#schedules tbody');
  renderSummary();

  if (!loaded) {
    tbody.replaceChildren(...(loadFailed ? [] : skeletonRows()));
    $('#table-panel').hidden = loadFailed;
    $('#empty').hidden = true;
    return;
  }
  tbody.removeAttribute('aria-busy');

  const active = document.activeElement;
  const key = active && tbody.contains(active) ? active.dataset.key : null;
  tbody.replaceChildren(...schedules.map(scheduleRow));
  if (key) focusKey(key);

  $('#empty').hidden = schedules.length > 0;
  $('#table-panel').hidden = schedules.length === 0;
}

function scheduleRow(s) {
  const k = (part) => `${s.id}:${part}`;
  const runBusy = busyKeys.has(k('run'));
  const toggleBusy = busyKeys.has(k('toggle'));
  return h('tr', null,
    h('td', { class: 'cell-name' },
      h('button', { type: 'button', class: 'link-btn truncate', title: `Edit ${s.name}`, 'data-key': k('name'), onclick: () => openEditor(s) }, s.name)),
    h('td', { 'data-label': 'Schedule' },
      h('div', { class: 'cell-stack' },
        h('code', { class: 'cron truncate', title: s.cron }, s.cron),
        nextRunLine(s))),
    h('td', { 'data-label': 'Containers' }, containerChips(s.containers)),
    h('td', { 'data-label': 'Last run' }, lastRunCell(s)),
    h('td', { class: 'cell-enabled', 'data-label': 'Enabled' },
      h('label', { class: `switch${toggleBusy ? ' is-busy' : ''}`, title: s.enabled ? 'Pause this schedule' : 'Resume this schedule' },
        h('input', {
          type: 'checkbox', role: 'switch', checked: s.enabled, disabled: toggleBusy,
          'aria-label': `${s.name} enabled`, 'data-key': k('toggle'),
          onchange: (e) => toggleEnabled(s, e.target.checked),
        }),
        h('span', { class: 'track' }))),
    h('td', { class: 'cell-actions' },
      h('button', {
        type: 'button', class: `btn btn-sm${runBusy ? ' is-busy' : ''}`, disabled: s.running || runBusy,
        title: s.running ? 'This schedule is running' : 'Restart its containers now',
        'data-key': k('run'), onclick: () => runNow(s),
      }, 'Run now'),
      h('button', {
        type: 'button', class: 'btn btn-sm btn-ghost btn-icon', 'aria-haspopup': 'menu', 'aria-expanded': 'false',
        'aria-label': `More actions for ${s.name}`, title: 'More actions', 'data-key': k('menu'),
        onclick: (e) => toggleMenu(e.currentTarget, s),
      }, '⋯')));
}

function nextRunLine(s) {
  if (!s.enabled) return h('span', null, h('span', { class: 'badge badge-neutral' }, 'Paused'));
  if (!s.nextRun) return h('span', { class: 'cell-sub' }, 'Not scheduled');
  return h('span', { class: 'cell-sub num truncate', title: fmtLong(s.nextRun) },
    `Next ${fmtRelative(s.nextRun)} · ${fmtShort(s.nextRun)}`);
}

function containerChips(names) {
  const shown = names.slice(0, CHIP_LIMIT);
  const rest = names.slice(CHIP_LIMIT);
  return h('div', { class: 'chips' },
    shown.map((c) => h('span', { class: 'chip', title: c }, c)),
    rest.length ? h('span', { class: 'chip chip-more', title: rest.join('\n') }, `+${rest.length} more`) : null);
}

function lastRunCell(s) {
  if (s.running) return h('span', { class: 'badge badge-run' }, 'Running');
  const r = s.lastRun;
  if (!r) return h('span', { class: 'badge badge-neutral' }, 'Never run');
  let badge;
  if (r.ok) badge = h('span', { class: 'badge badge-ok' }, 'Succeeded');
  else if (r.total > 1 && r.failed < r.total) badge = h('span', { class: 'badge badge-fail' }, `${r.failed} of ${r.total} failed`);
  else badge = h('span', { class: 'badge badge-fail' }, 'Failed');
  return h('div', { class: 'cell-stack' },
    h('span', null, badge),
    h('span', { class: 'cell-sub num', title: fmtLong(r.startedAt) },
      `${fmtRelative(r.startedAt)} · ${r.trigger === 'manual' ? 'manual' : 'scheduled'}`));
}

async function toggleEnabled(s, enabled) {
  const key = `${s.id}:toggle`;
  if (busyKeys.has(key)) return;
  busyKeys.add(key);
  s.enabled = enabled; // show the new state straight away
  renderSchedules();
  try {
    await api('PUT', `/api/schedules/${s.id}`, {
      name: s.name, cron: s.cron, containers: s.containers, stopTimeoutSec: s.stopTimeoutSec, enabled,
    });
    toast(enabled ? 'It will run on its schedule again.' : 'It will not run until you turn it back on.',
      { title: `${s.name} ${enabled ? 'resumed' : 'paused'}` });
  } catch (err) {
    s.enabled = !enabled;
    toast(err.message, { error: true, title: `Could not ${enabled ? 'resume' : 'pause'} ${s.name}` });
  } finally {
    busyKeys.delete(key);
  }
  await loadSchedules();
}

async function runNow(s) {
  const key = `${s.id}:run`;
  if (busyKeys.has(key)) return;
  busyKeys.add(key);
  renderSchedules();
  try {
    await api('POST', `/api/schedules/${s.id}/run`);
    toast(`Restarting ${plural(s.containers.length, 'container')}, one at a time.`, { info: true, title: `${s.name} started` });
  } catch (err) {
    toast(err.message, { error: true, title: `Could not run ${s.name}` });
  } finally {
    busyKeys.delete(key);
  }
  await loadSchedules();
}

async function removeSchedule(s) {
  await confirmDialog({
    title: `Delete “${s.name}”?`,
    text: 'The schedule and its run history will be removed. The containers themselves are not touched. This cannot be undone.',
    confirmLabel: 'Delete schedule',
    action: async () => {
      await api('DELETE', `/api/schedules/${s.id}`);
      toast('The schedule and its history were removed.', { title: `Deleted ${s.name}` });
      await loadSchedules();
    },
  });
}

// ---------- row menu ----------

const menu = $('#menu');
let menuTrigger = null;

function toggleMenu(trigger, s) {
  if (menuTrigger === trigger) {
    closeMenu(true);
    return;
  }
  closeMenu(false);
  menuTrigger = trigger;
  trigger.setAttribute('aria-expanded', 'true');

  const item = (label, fn, cls) => h('button', {
    type: 'button', role: 'menuitem', tabindex: '-1', class: cls,
    onclick: () => { closeMenu(true); fn(); },
  }, label);
  menu.replaceChildren(
    item('Edit', () => openEditor(s)),
    item('View history', () => openHistory(s)),
    h('hr', { role: 'separator' }),
    item('Delete…', () => removeSchedule(s), 'danger'));
  menu.setAttribute('aria-label', `Actions for ${s.name}`);
  menu.hidden = false;

  const r = trigger.getBoundingClientRect();
  const mw = menu.offsetWidth;
  const mh = menu.offsetHeight;
  let top = r.bottom + 4;
  if (top + mh > window.innerHeight - 8) top = Math.max(8, r.top - mh - 4);
  const left = Math.max(8, Math.min(r.right - mw, window.innerWidth - mw - 8));
  menu.style.top = `${top}px`;
  menu.style.left = `${left}px`;
  menu.querySelector('[role="menuitem"]').focus();
}

function closeMenu(restoreFocus) {
  if (!menuTrigger) return;
  const trigger = menuTrigger;
  menuTrigger = null;
  menu.hidden = true;
  trigger.setAttribute('aria-expanded', 'false');
  if (restoreFocus && trigger.isConnected) trigger.focus();
  if (pendingRender) {
    pendingRender = false;
    renderSchedules();
  }
}

menu.addEventListener('keydown', (e) => {
  const items = [...menu.querySelectorAll('[role="menuitem"]')];
  const i = items.indexOf(document.activeElement);
  let next = null;
  if (e.key === 'ArrowDown') next = items[(i + 1) % items.length];
  else if (e.key === 'ArrowUp') next = items[(i - 1 + items.length) % items.length];
  else if (e.key === 'Home') next = items[0];
  else if (e.key === 'End') next = items[items.length - 1];
  else if (e.key === 'Escape' || e.key === 'Tab') {
    e.preventDefault();
    closeMenu(true);
    return;
  } else return;
  e.preventDefault();
  next.focus();
});
document.addEventListener('pointerdown', (e) => {
  if (menuTrigger && !menu.contains(e.target) && !menuTrigger.contains(e.target)) closeMenu(false);
});
window.addEventListener('resize', () => closeMenu(false));
window.addEventListener('scroll', () => closeMenu(false), true);

// ---------- confirmation dialog ----------

const confirmEl = $('#confirm');
let confirmState = null;

function confirmDialog({ title, text, confirmLabel, action }) {
  $('#confirm-title').textContent = title;
  $('#confirm-text').textContent = text;
  $('#confirm-ok').textContent = confirmLabel;
  returnFocusOnClose(confirmEl);
  return new Promise((resolve) => {
    confirmState = { action, resolve, busy: false, ok: false };
    confirmEl.showModal();
    $('#confirm-cancel').focus(); // the safe choice has focus
  });
}

confirmEl.addEventListener('submit', async (e) => {
  const st = confirmState;
  if (!st || !e.submitter || e.submitter.value !== 'ok') return; // Cancel closes natively
  e.preventDefault();
  st.busy = true;
  $('#confirm-cancel').disabled = true;
  try {
    await busy($('#confirm-ok'), st.action);
    st.ok = true;
  } catch (err) {
    toast(err.message, { error: true, title: 'That did not work' });
  } finally {
    st.busy = false;
    $('#confirm-cancel').disabled = false;
  }
  confirmEl.close();
});
confirmEl.addEventListener('cancel', (e) => {
  if (confirmState && confirmState.busy) e.preventDefault();
});
confirmEl.addEventListener('close', () => {
  const st = confirmState;
  confirmState = null;
  if (st) st.resolve(st.ok);
});
closeOnBackdrop(confirmEl, () => !(confirmState && confirmState.busy));

// ---------- editor ----------

const editor = $('#editor');
const form = $('#editor-form');
const search = $('#container-search');
const F = {
  name: $('#f-name'),
  cron: $('#f-cron'),
  timeout: $('#f-timeout'),
  enabled: $('#f-enabled'),
};
const FIELDS = {
  name: { input: F.name, error: $('#f-name-err') },
  cron: { input: F.cron, error: $('#f-cron-err') },
  containers: { input: search, error: $('#f-containers-err') },
  timeout: { input: F.timeout, error: $('#f-timeout-err') },
};

let editing = null;          // schedule being edited, or null for a new one
let selected = [];           // container names, in restart order
let containers = [];         // from /api/containers
let containersState = 'idle'; // idle | loading | ok | error
let containersError = null;
let containersSeq = 0;
let saving = false;

function openEditor(s) {
  editing = s || null;
  $('#editor-title').textContent = s ? 'Edit schedule' : 'New schedule';
  $('#editor-sub').textContent = s ? s.name : '';
  $('#editor-sub').hidden = !s;
  $('#save').textContent = s ? 'Save changes' : 'Create schedule';
  F.name.value = s ? s.name : '';
  F.cron.value = s ? s.cron : '0 3 * * *';
  F.timeout.value = s ? s.stopTimeoutSec : 10;
  F.enabled.checked = s ? s.enabled : true;
  selected = s ? [...s.containers] : [];
  search.value = '';
  activeIndex = -1;
  clearErrors();
  renderSelected();
  renderPicker();
  updatePreview(true);
  returnFocusOnClose(editor);
  editor.showModal();
  F.name.focus();
  loadContainers();
}

async function loadContainers() {
  const seq = ++containersSeq;
  containersState = 'loading';
  renderPicker();
  try {
    const list = await api('GET', '/api/containers');
    if (seq !== containersSeq) return;
    containers = list.sort((a, b) => a.name.localeCompare(b.name));
    containersState = 'ok';
  } catch (err) {
    if (seq !== containersSeq) return;
    containers = [];
    containersState = 'error';
    containersError = err;
  }
  renderSelected();
  renderPicker();
}

// --- field errors ---

function setFieldError(key, message) {
  const f = FIELDS[key];
  f.error.textContent = message || '';
  f.error.hidden = !message;
  if (message) f.input.setAttribute('aria-invalid', 'true');
  else f.input.removeAttribute('aria-invalid');
}

function showFormBanner(message) {
  const box = $('#editor-error');
  $('.banner-text', box).textContent = message || '';
  box.hidden = !message;
}

function clearErrors() {
  for (const key of Object.keys(FIELDS)) setFieldError(key, null);
  showFormBanner(null);
}

function clearFieldError(key) {
  if (FIELDS[key].error.hidden) return;
  setFieldError(key, null);
  if (Object.values(FIELDS).every((f) => f.error.hidden)) showFormBanner(null);
}

function showErrors(errs) {
  const keys = Object.keys(errs);
  for (const key of Object.keys(FIELDS)) setFieldError(key, errs[key] || null);
  if (keys.length) {
    showFormBanner(keys.length === 1 ? 'Check the field marked below.' : `Check the ${keys.length} fields marked below.`);
    FIELDS[keys[0]].input.focus();
  }
}

// fieldFor maps a server error message to the field it is about.
function fieldFor(message) {
  const m = message.toLowerCase();
  if (/^name\b/.test(m)) return 'name';
  if (m.includes('cron')) return 'cron';
  if (m.includes('stop timeout')) return 'timeout';
  if (m.includes('container')) return 'containers';
  return null;
}

function validate() {
  const errs = {};
  const name = F.name.value.trim();
  if (!name) errs.name = 'Give the schedule a name.';
  else if (name.length > MAX_NAME_LEN) errs.name = `Use at most ${MAX_NAME_LEN} characters.`;

  const cron = F.cron.value.trim();
  if (!cron) errs.cron = 'Enter a cron expression.';
  else if (previewState.expr === cron && previewState.valid === false) errs.cron = 'This is not a valid cron expression; see below.';

  const self = containers.find((c) => c.self && selected.includes(c.name));
  if (selected.length === 0) errs.containers = 'Pick at least one container.';
  else if (self) errs.containers = `“${self.name}” is Cyclops itself, which cannot restart its own container.`;

  const raw = String(F.timeout.value).trim();
  const n = Number(raw);
  if (raw === '' || !Number.isInteger(n) || n < 0 || n > MAX_STOP_TIMEOUT) {
    errs.timeout = `Enter a whole number of seconds from 0 to ${MAX_STOP_TIMEOUT}.`;
  }
  return errs;
}

// --- selected containers ---

function addContainer(name) {
  name = cleanName(name);
  if (!name || selected.includes(name)) return;
  selected.push(name);
  clearFieldError('containers');
  renderSelected();
  renderPicker();
}

function removeContainer(name) {
  const i = selected.indexOf(name);
  if (i < 0) return;
  selected.splice(i, 1);
  renderSelected();
  renderPicker();
  return i;
}

function toggleContainer(name) {
  if (selected.includes(name)) removeContainer(name);
  else addContainer(name);
}

function moveContainer(from, to) {
  if (from === to || to < 0 || to >= selected.length) return;
  const [name] = selected.splice(from, 1);
  selected.splice(to, 0, name);
  renderSelected();
}

let dragFrom = -1;

function renderSelected() {
  const known = new Map(containers.map((c) => [c.name, c]));
  const list = $('#selected');
  if (selected.length === 0) {
    list.replaceChildren(h('li', { class: 'placeholder' }, 'No containers yet. Pick them from the list below.'));
    return;
  }
  list.replaceChildren(...selected.map((name, i) => {
    const c = known.get(name);
    let pill = null;
    if (c && c.self) pill = h('span', { class: 'pill pill-fail' }, 'Cyclops itself');
    else if (!c && containersState === 'ok') pill = h('span', { class: 'pill pill-warn', title: 'It will be looked up by name on every run' }, 'Not found');
    const last = i === selected.length - 1;
    const li = h('li', { draggable: 'true' },
      h('span', { class: 'grip', 'aria-hidden': 'true', title: 'Drag to reorder' }, '⋮⋮'),
      h('span', { class: 'order', 'aria-hidden': 'true' }, i + 1),
      h('span', { class: `dot ${c ? c.state : 'unknown'}`, title: c ? c.state : 'Unknown' }),
      h('span', { class: 'cname', title: name }, name),
      pill,
      h('span', { class: 'spacer' }),
      h('span', { class: 'row-btns' },
        h('button', {
          type: 'button', class: 'btn btn-ghost btn-icon btn-sm', title: 'Move up', 'aria-label': `Move ${name} up`,
          'data-key': `up:${name}`, disabled: i === 0,
          onclick: () => { moveContainer(i, i - 1); focusKey(`up:${name}`) || focusKey(`down:${name}`); },
        }, '↑'),
        h('button', {
          type: 'button', class: 'btn btn-ghost btn-icon btn-sm', title: 'Move down', 'aria-label': `Move ${name} down`,
          'data-key': `down:${name}`, disabled: last,
          onclick: () => { moveContainer(i, i + 1); focusKey(`down:${name}`) || focusKey(`up:${name}`); },
        }, '↓'),
        h('button', {
          type: 'button', class: 'btn btn-ghost btn-icon btn-sm', title: 'Remove', 'aria-label': `Remove ${name}`,
          'data-key': `rm:${name}`,
          onclick: () => {
            const at = removeContainer(name);
            const next = selected[Math.min(at, selected.length - 1)];
            if (!next || !focusKey(`rm:${next}`)) search.focus();
          },
        }, '×')));

    li.addEventListener('dragstart', (e) => {
      dragFrom = i;
      e.dataTransfer.effectAllowed = 'move';
      e.dataTransfer.setData('text/plain', name);
      li.classList.add('dragging');
    });
    li.addEventListener('dragend', () => {
      dragFrom = -1;
      renderSelected();
    });
    li.addEventListener('dragover', (e) => {
      if (dragFrom < 0) return;
      e.preventDefault();
      const r = li.getBoundingClientRect();
      const after = e.clientY - r.top > r.height / 2;
      li.classList.toggle('drop-after', after);
      li.classList.toggle('drop-before', !after);
    });
    li.addEventListener('dragleave', () => li.classList.remove('drop-before', 'drop-after'));
    li.addEventListener('drop', (e) => {
      if (dragFrom < 0) return;
      e.preventDefault();
      let to = li.classList.contains('drop-after') ? i + 1 : i;
      if (dragFrom < to) to -= 1;
      const from = dragFrom;
      dragFrom = -1;
      moveContainer(from, to);
    });
    return li;
  }));
}

// --- container picker (a combobox: focus stays in the search box) ---

let pickerOptions = []; // { el, act, disabled, name, kind: 'container' | 'add' }
let activeIndex = -1;

function pickerNote(text, isError) {
  return h('li', { class: `note${isError ? ' error' : ''}`, role: 'presentation' }, text);
}

function renderPicker(autoActive = false) {
  const list = $('#container-list');
  const raw = cleanName(search.value);
  const q = raw.toLowerCase();
  const rows = [];
  pickerOptions = [];

  const addOption = (li, act, disabled, name, kind) => {
    const i = pickerOptions.length;
    li.id = `opt-${i}`;
    li.classList.add('option');
    li.setAttribute('role', 'option');
    li.addEventListener('mousedown', (e) => e.preventDefault()); // keep focus in the search box
    if (!disabled) li.addEventListener('click', () => { activeIndex = i; act(); });
    pickerOptions.push({ el: li, act, disabled, name, kind });
    rows.push(li);
  };

  if (containersState === 'loading' || containersState === 'idle') {
    rows.push(pickerNote('Loading containers…'));
  } else if (containersState === 'error') {
    rows.push(pickerNote(`Could not list containers. ${containersError.message} You can still add containers by name.`, true));
  } else {
    const items = containers.filter((c) => !q || c.name.toLowerCase().includes(q) || c.image.toLowerCase().includes(q));
    for (const c of items) {
      const picked = selected.includes(c.name);
      addOption(h('li', {
        'aria-selected': picked ? 'true' : 'false',
        'aria-disabled': c.self ? 'true' : null,
        title: c.self ? 'Cyclops cannot restart its own container' : null,
      },
      h('span', { class: `dot ${c.state}`, title: c.state }),
      h('span', { class: 'cname' }, c.name),
      c.self ? h('span', { class: 'pill' }, 'This container') : null,
      h('span', { class: 'image' }, c.image),
      h('span', { class: 'status' }, c.status),
      h('span', { class: 'tick', 'aria-hidden': 'true' }, picked ? '✓' : '')),
      () => toggleContainer(c.name), c.self, c.name, 'container');
    }
    if (items.length === 0 && !raw) rows.push(pickerNote('No containers found on this Docker host. You can still add containers by name.'));
  }

  if (raw && !containers.some((c) => c.name === raw)) {
    if (NAME_RE.test(raw)) {
      addOption(h('li', { 'aria-selected': selected.includes(raw) ? 'true' : 'false' },
        h('span', { class: 'dot unknown' }),
        h('span', { class: 'cname' }, `Add “${raw}”`),
        h('span', { class: 'image' }, 'by name; it does not need to exist yet')),
      () => { addContainer(raw); clearSearch(); }, false, raw, 'add');
    } else {
      rows.push(pickerNote(`“${raw}” is not a valid container name. Use letters, digits, “_”, “.” and “-”.`, true));
    }
  }

  list.replaceChildren(...rows);

  if (autoActive) {
    // Highlight what Enter would pick: an exact match, else the first one that can be picked.
    const exact = pickerOptions.findIndex((o) => !o.disabled && o.kind === 'container' && o.name === raw);
    activeIndex = raw ? (exact >= 0 ? exact : pickerOptions.findIndex((o) => !o.disabled)) : -1;
  }
  setActive(Math.min(activeIndex, pickerOptions.length - 1), false);
}

function setActive(i, scroll = true) {
  activeIndex = i;
  pickerOptions.forEach((o, j) => o.el.classList.toggle('active', j === i));
  if (i >= 0 && pickerOptions[i]) {
    search.setAttribute('aria-activedescendant', pickerOptions[i].el.id);
    if (scroll) pickerOptions[i].el.scrollIntoView({ block: 'nearest' });
  } else {
    search.removeAttribute('aria-activedescendant');
  }
}

function stepActive(delta) {
  const n = pickerOptions.length;
  if (!n) return;
  let i = activeIndex;
  for (let tries = 0; tries < n; tries++) {
    i = i < 0 ? (delta > 0 ? 0 : n - 1) : (i + delta + n) % n;
    if (!pickerOptions[i].disabled) {
      setActive(i);
      return;
    }
  }
}

function clearSearch() {
  search.value = '';
  activeIndex = -1;
  renderPicker();
}

search.addEventListener('input', () => renderPicker(true));
search.addEventListener('keydown', (e) => {
  if (e.key === 'ArrowDown') {
    e.preventDefault();
    stepActive(1);
  } else if (e.key === 'ArrowUp') {
    e.preventDefault();
    stepActive(-1);
  } else if (e.key === 'Enter') {
    e.preventDefault();
    const opt = pickerOptions[activeIndex];
    if (!opt || opt.disabled) return;
    const typed = search.value.trim() !== '';
    opt.act();
    if (typed && search.value) clearSearch();
  } else if (e.key === 'Escape' && search.value) {
    e.preventDefault(); // clear the search instead of closing the dialog
    clearSearch();
  }
});

// --- cron preview ---

let previewTimer;
let previewSeq = 0;
let previewState = { expr: null, valid: null, error: '' };

function updatePresets() {
  const expr = F.cron.value.trim();
  document.querySelectorAll('[data-cron]').forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.cron === expr)));
}

function updatePreview(immediate) {
  clearTimeout(previewTimer);
  updatePresets();
  const expr = F.cron.value.trim();
  previewTimer = setTimeout(() => runPreview(expr), immediate ? 0 : 250);
}

async function runPreview(expr) {
  const seq = ++previewSeq;
  const box = $('#preview');
  const message = (text) => h('span', { class: 'msg' }, text);
  if (!expr) {
    previewState = { expr, valid: false, error: '' };
    box.className = 'preview';
    box.replaceChildren(message('Enter a cron expression to see when it will run.'));
    return;
  }
  try {
    const p = await api('POST', '/api/cron/preview', { expr });
    if (seq !== previewSeq) return;
    previewState = { expr, valid: p.valid, error: p.error || '' };
    if (!p.valid) {
      box.className = 'preview invalid';
      box.replaceChildren(message(sentence(p.error)));
      return;
    }
    clearFieldError('cron');
    box.className = 'preview';
    const zone = p.timezone && p.timezone !== 'Local' ? p.timezone : '';
    box.replaceChildren(
      h('div', { class: 'preview-head' }, h('span', null, `Next ${p.next.length} runs`), h('span', null, zone)),
      h('ol', { class: 'preview-list' }, p.next.map((t) => h('li', null,
        h('span', null, fmtLong(t)),
        h('span', { class: 'rel' }, fmtRelative(t))))));
  } catch (err) {
    if (seq !== previewSeq) return;
    previewState = { expr, valid: null, error: '' };
    box.className = 'preview';
    box.replaceChildren(message(`Could not check the expression. ${err.message}`));
  }
}

// --- editor events ---

F.name.addEventListener('input', () => clearFieldError('name'));
F.cron.addEventListener('input', () => {
  clearFieldError('cron');
  updatePreview(false);
});
F.timeout.addEventListener('input', () => clearFieldError('timeout'));
document.querySelectorAll('[data-cron]').forEach((b) => b.addEventListener('click', () => {
  F.cron.value = b.dataset.cron;
  clearFieldError('cron');
  updatePreview(true);
}));
editor.querySelectorAll('[data-close]').forEach((b) => b.addEventListener('click', () => editor.close()));
editor.addEventListener('cancel', (e) => {
  if (saving) e.preventDefault();
});

form.addEventListener('submit', async (e) => {
  e.preventDefault();
  if (saving) return;
  const errs = validate();
  showErrors(errs);
  if (Object.keys(errs).length) return;

  const body = {
    name: F.name.value.trim(),
    cron: F.cron.value.trim(),
    containers: selected,
    stopTimeoutSec: Number(F.timeout.value),
    enabled: F.enabled.checked,
  };
  saving = true;
  try {
    await busy($('#save'), async () => {
      try {
        if (editing) await api('PUT', `/api/schedules/${editing.id}`, body);
        else await api('POST', '/api/schedules', body);
      } catch (err) {
        const field = fieldFor(err.message);
        if (field) showErrors({ [field]: err.message });
        else showFormBanner(err.message);
        return;
      }
      const created = !editing;
      saving = false;
      editor.close();
      toast(body.enabled ? 'It will run on its schedule.' : 'It is paused until you turn it on.',
        { title: `${created ? 'Created' : 'Saved'} ${body.name}` });
      await loadSchedules();
    });
  } finally {
    saving = false;
  }
});

// ---------- history drawer ----------

const historyEl = $('#history');
let historyFor = null;
let historySeq = 0;

function openHistory(s) {
  historyFor = s;
  $('#history-name').textContent = s.name;
  $('#history-body').replaceChildren(h('ul', { class: 'runs', 'aria-hidden': 'true' },
    [1, 2, 3].map(() => h('li', { class: 'run' }, h('div', { class: 'run-head' },
      h('div', { class: 'run-when' }, h('span', { class: 'skeleton w-60' }), h('span', { class: 'skeleton w-40' })))))));
  returnFocusOnClose(historyEl);
  historyEl.showModal();
  renderHistory();
}

async function renderHistory() {
  if (!historyFor) return;
  const seq = ++historySeq;
  const id = historyFor.id;
  const body = $('#history-body');
  try {
    const runs = await api('GET', `/api/schedules/${id}/runs`);
    if (seq !== historySeq || !historyFor || historyFor.id !== id) return;
    const current = schedules.find((x) => x.id === id) || historyFor;
    const items = [];
    if (current.running) {
      items.push(h('li', { class: 'run live' }, h('div', { class: 'run-head' },
        h('div', { class: 'run-when' },
          h('strong', null, 'In progress'),
          h('span', { class: 'run-meta' }, 'The results appear here when the run finishes.')),
        h('span', { class: 'badge badge-run' }, 'Running'))));
    }
    items.push(...runs.map(runItem));
    if (items.length === 0) {
      const due = current.enabled && current.nextRun ? `The first run is due ${fmtRelative(current.nextRun)}.` : 'It has not run yet.';
      body.replaceChildren(h('div', { class: 'empty-state' },
        h('h2', null, 'No runs yet'),
        h('p', null, `${due} Use Run now to try it straight away.`)));
      return;
    }
    body.replaceChildren(h('ul', { class: 'runs' }, items));
  } catch (err) {
    if (seq !== historySeq) return;
    body.replaceChildren(h('div', { class: 'banner banner-error', role: 'alert' },
      h('span', { class: 'banner-text' }, `Could not load the history. ${err.message}`)));
  }
}

function runItem(r) {
  const results = r.results || [];
  const failed = results.filter((x) => !x.ok).length;
  const total = results.length;
  let badge;
  if (failed === 0) badge = h('span', { class: 'badge badge-ok' }, 'Succeeded');
  else if (failed < total) badge = h('span', { class: 'badge badge-fail' }, `${failed} of ${total} failed`);
  else badge = h('span', { class: 'badge badge-fail' }, 'Failed');
  const meta = [
    r.trigger === 'manual' ? 'Manual' : 'Scheduled',
    fmtDuration(r.startedAt, r.finishedAt),
    total ? `${total - failed} ok, ${failed} failed` : 'no containers',
  ].filter(Boolean).join(' · ');
  return h('li', { class: 'run' },
    h('div', { class: 'run-head' },
      h('div', { class: 'run-when' },
        h('strong', { title: fmtLong(r.startedAt) }, fmtTime(r.startedAt)),
        h('span', { class: 'run-meta' }, meta)),
      badge),
    total ? h('ul', { class: 'results' }, results.map((x) => h('li', { class: x.ok ? 'ok' : 'fail' },
      h('span', { class: 'mark', 'aria-hidden': 'true' }, x.ok ? '✓' : '✗'),
      h('span', { class: 'cname' }, h('span', { class: 'sr-only' }, x.ok ? 'Restarted: ' : 'Failed: '), x.container),
      x.error ? h('span', { class: 'err' }, sentence(x.error)) : null))) : null);
}

$('#history-close').addEventListener('click', () => historyEl.close());
historyEl.addEventListener('close', () => {
  historyFor = null;
  historySeq++;
});
closeOnBackdrop(historyEl);

// ---------- start ----------

$('#new').addEventListener('click', () => openEditor(null));
$('#empty-new').addEventListener('click', () => openEditor(null));
$('#retry').addEventListener('click', (e) => busy(e.currentTarget, loadSchedules));
$('#logout').addEventListener('click', (e) => busy(e.currentTarget, async () => {
  try { await api('POST', '/logout'); } catch { /* the session is going either way */ }
  location.href = '/login';
}));
document.addEventListener('visibilitychange', () => {
  if (!document.hidden && loaded && Date.now() - lastLoadAt > REFRESH_MS / 2) refresh();
});
setInterval(renderUpdated, 5000);

(async function init() {
  renderSchedules(); // skeleton rows
  try {
    const me = await api('GET', '/api/me');
    timezone = me.timezone || '';
    if (timezone) {
      $('#tz-name').textContent = timezone;
      $('#tz').hidden = false;
    }
    $('#tz-note').textContent = timezone
      ? `Times are shown in ${timezone}, the server's time zone.`
      : 'Times are shown in your browser\'s time zone.';
    $('#version').textContent = me.version ? `Cyclops ${me.version}` : 'Cyclops';
    if (me.authEnabled) {
      $('#user-name').textContent = me.username;
      $('#avatar').textContent = (me.username || '?').slice(0, 1);
      $('#user').hidden = false;
      $('#user-sep').hidden = !timezone;
      $('#logout').hidden = false;
    }
  } catch (err) {
    if (err.status === 401) return;
    setPageError(err);
  }
  await loadSchedules();
}());
