'use strict';

// ---------- helpers ----------

const $ = (sel) => document.querySelector(sel);
const NAME_RE = /^[a-zA-Z0-9][a-zA-Z0-9_.-]+$/;
const REFRESH_MS = 15000;

let timezone = '';

async function api(method, path, body) {
  const opts = { method, credentials: 'same-origin', headers: { 'X-Cyclops': '1' } };
  if (method !== 'GET') {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body ?? {});
  }
  const res = await fetch(path, opts);
  if (res.status === 401) {
    location.href = '/login';
    throw new Error('Not logged in');
  }
  if (res.status === 204) return null;
  const data = await res.json().catch(() => null);
  if (!res.ok) throw new Error((data && data.error) || `${res.status} ${res.statusText}`);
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

function fmtTime(t) {
  const opts = { dateStyle: 'medium', timeStyle: 'short' };
  try {
    return new Date(t).toLocaleString(undefined, timezone ? { ...opts, timeZone: timezone } : opts);
  } catch {
    return new Date(t).toLocaleString(undefined, opts);
  }
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' });
function fmtRelative(t) {
  const secs = (new Date(t) - Date.now()) / 1000;
  const abs = Math.abs(secs);
  if (abs < 45) return secs >= 0 ? 'in a moment' : 'just now';
  if (abs < 3600) return rtf.format(Math.round(secs / 60), 'minute');
  if (abs < 86400) return rtf.format(Math.round(secs / 3600), 'hour');
  return rtf.format(Math.round(secs / 86400), 'day');
}

function fmtDuration(a, b) {
  const ms = new Date(b) - new Date(a);
  if (!(ms >= 0)) return '';
  return ms < 1000 ? `${ms} ms` : `${(ms / 1000).toFixed(1)} s`;
}

let toastTimer;
function toast(msg, isError) {
  const el = $('#toast');
  el.textContent = msg;
  el.classList.toggle('error', Boolean(isError));
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.hidden = true; }, 4000);
}

function showError(box, err) {
  box.textContent = err ? err.message || String(err) : '';
  box.hidden = !err;
}

// ---------- schedules table ----------

let schedules = [];

async function loadSchedules() {
  try {
    schedules = await api('GET', '/api/schedules');
    showError($('#error'), null);
    renderSchedules();
  } catch (err) {
    showError($('#error'), err);
  }
}

function lastRunCell(s) {
  if (s.running) return h('span', { class: 'badge running' }, 'running…');
  const r = s.lastRun;
  if (!r) return h('span', { class: 'muted' }, 'never');
  const label = r.ok ? 'ok' : (r.total > 1 ? `${r.failed} of ${r.total} failed` : 'failed');
  return h('div', null,
    h('span', { class: `badge ${r.ok ? 'ok' : 'fail'}` }, label),
    h('div', { class: 'muted small', title: fmtTime(r.startedAt) }, `${fmtRelative(r.startedAt)} · ${r.trigger}`));
}

function renderSchedules() {
  const tbody = $('#schedules tbody');
  tbody.replaceChildren(...schedules.map((s) => h('tr', null,
    h('td', { class: 'name' }, s.name),
    h('td', null,
      h('code', null, s.cron),
      h('div', { class: 'muted small' },
        s.enabled && s.nextRun
          ? h('span', { title: fmtTime(s.nextRun) }, `next ${fmtTime(s.nextRun)} (${fmtRelative(s.nextRun)})`)
          : 'not scheduled')),
    h('td', null, h('div', { class: 'chips' }, s.containers.map((c) => h('span', { class: 'chip' }, c)))),
    h('td', null, h('label', { class: 'switch', title: s.enabled ? 'Disable' : 'Enable' },
      h('input', { type: 'checkbox', checked: s.enabled, 'aria-label': `Enable ${s.name}`, onchange: (e) => toggleEnabled(s, e.target) }),
      h('span', { class: 'slider' }))),
    h('td', null, lastRunCell(s)),
    h('td', { class: 'right actions-cell' },
      h('button', { class: 'btn small', type: 'button', disabled: s.running, onclick: () => runNow(s) }, 'Run now'),
      h('button', { class: 'btn small ghost', type: 'button', onclick: () => openEditor(s) }, 'Edit'),
      h('button', { class: 'btn small ghost', type: 'button', onclick: () => openHistory(s) }, 'History'),
      h('button', { class: 'btn small ghost danger', type: 'button', onclick: () => removeSchedule(s) }, 'Delete')),
  )));
  $('#empty').hidden = schedules.length > 0;
  $('.table-wrap').hidden = schedules.length === 0;
}

async function toggleEnabled(s, input) {
  input.disabled = true;
  try {
    await api('PUT', `/api/schedules/${s.id}`, {
      name: s.name, cron: s.cron, containers: s.containers, stopTimeoutSec: s.stopTimeoutSec, enabled: input.checked,
    });
    toast(`${s.name} ${input.checked ? 'enabled' : 'disabled'}`);
  } catch (err) {
    input.checked = !input.checked;
    toast(err.message, true);
  }
  await loadSchedules();
}

async function runNow(s) {
  try {
    await api('POST', `/api/schedules/${s.id}/run`);
    toast(`Running ${s.name}…`);
  } catch (err) {
    toast(err.message, true);
  }
  await loadSchedules();
  // Restarts usually finish within seconds; check back soon.
  setTimeout(loadSchedules, 2000);
}

async function removeSchedule(s) {
  if (!confirm(`Delete the schedule "${s.name}" and its history?`)) return;
  try {
    await api('DELETE', `/api/schedules/${s.id}`);
    toast(`Deleted ${s.name}`);
  } catch (err) {
    toast(err.message, true);
  }
  await loadSchedules();
}

// ---------- editor ----------

const editor = $('#editor');
const form = $('#editor-form');
const F = {
  name: form.elements.namedItem('name'),
  cron: form.elements.namedItem('cron'),
  stopTimeoutSec: form.elements.namedItem('stopTimeoutSec'),
  enabled: form.elements.namedItem('enabled'),
};
let editing = null; // schedule being edited, or null for a new one
let selected = [];  // container names, in restart order
let containers = []; // from /api/containers
let containersError = null;

async function openEditor(s) {
  editing = s || null;
  $('#editor-title').textContent = s ? `Edit ${s.name}` : 'New schedule';
  F.name.value = s ? s.name : '';
  F.cron.value = s ? s.cron : '0 3 * * *';
  F.stopTimeoutSec.value = s ? s.stopTimeoutSec : 10;
  F.enabled.checked = s ? s.enabled : true;
  selected = s ? [...s.containers] : [];
  $('#container-search').value = '';
  showError($('#editor-error'), null);
  renderSelected();
  renderPicker();
  updatePreview();
  editor.showModal();
  F.name.focus();

  try {
    containers = await api('GET', '/api/containers');
    containersError = null;
  } catch (err) {
    containers = [];
    containersError = err;
  }
  renderSelected();
  renderPicker();
}

function addContainer(name) {
  name = name.trim().replace(/^\//, '');
  if (!name || selected.includes(name)) return;
  selected.push(name);
  renderSelected();
  renderPicker();
}

function moveContainer(i, delta) {
  const j = i + delta;
  if (j < 0 || j >= selected.length) return;
  [selected[i], selected[j]] = [selected[j], selected[i]];
  renderSelected();
}

function removeContainer(name) {
  selected = selected.filter((n) => n !== name);
  renderSelected();
  renderPicker();
}

function renderSelected() {
  const known = new Map(containers.map((c) => [c.name, c]));
  const list = $('#selected');
  if (selected.length === 0) {
    list.replaceChildren(h('li', { class: 'muted placeholder' }, 'No containers picked yet.'));
    return;
  }
  list.replaceChildren(...selected.map((name, i) => {
    const c = known.get(name);
    let note = null;
    if (c && c.self) note = h('span', { class: 'warn small' }, 'this is Cyclops itself');
    else if (!c && containers.length) note = h('span', { class: 'muted small' }, 'not found right now');
    return h('li', null,
      h('span', { class: 'order' }, `${i + 1}.`),
      h('span', { class: 'cname' }, name),
      note,
      h('span', { class: 'spacer' }),
      h('button', { type: 'button', class: 'icon-btn', title: 'Move up', 'aria-label': `Move ${name} up`, disabled: i === 0, onclick: () => moveContainer(i, -1) }, '↑'),
      h('button', { type: 'button', class: 'icon-btn', title: 'Move down', 'aria-label': `Move ${name} down`, disabled: i === selected.length - 1, onclick: () => moveContainer(i, 1) }, '↓'),
      h('button', { type: 'button', class: 'icon-btn', title: 'Remove', 'aria-label': `Remove ${name}`, onclick: () => removeContainer(name) }, '×'));
  }));
}

function renderPicker() {
  const list = $('#container-list');
  if (containersError) {
    list.replaceChildren(h('li', { class: 'muted' }, `Could not list containers: ${containersError.message}. You can still type names.`));
    return;
  }
  const q = $('#container-search').value.trim().toLowerCase();
  const items = containers.filter((c) => !q || c.name.toLowerCase().includes(q) || c.image.toLowerCase().includes(q));
  const rows = items.map((c) => {
    const picked = selected.includes(c.name);
    return h('li', null, h('button', {
      type: 'button',
      class: `pick${picked ? ' picked' : ''}`,
      disabled: c.self,
      title: c.self ? 'Cyclops cannot restart its own container' : '',
      onclick: () => (picked ? removeContainer(c.name) : addContainer(c.name)),
    },
    h('span', { class: `dot ${c.state}` }),
    h('span', { class: 'cname' }, c.name),
    c.self ? h('span', { class: 'muted small' }, '(this container)') : null,
    h('span', { class: 'muted small image' }, c.image),
    h('span', { class: 'muted small' }, c.status),
    h('span', { class: 'tick' }, picked ? '✓' : '')));
  });
  const raw = $('#container-search').value.trim().replace(/^\//, '');
  if (raw && !containers.some((c) => c.name === raw)) {
    rows.push(h('li', null, NAME_RE.test(raw)
      ? h('button', { type: 'button', class: 'pick', onclick: () => { addContainer(raw); $('#container-search').value = ''; renderPicker(); } },
        h('span', { class: 'cname' }, `Add "${raw}"`), h('span', { class: 'muted small' }, 'by name (it does not need to exist yet)'))
      : h('span', { class: 'muted small' }, `"${raw}" is not a valid container name`)));
  }
  if (rows.length === 0) rows.push(h('li', { class: 'muted' }, containers.length ? 'No matches.' : 'No containers found.'));
  list.replaceChildren(...rows);
}

let previewTimer;
let previewSeq = 0;
function updatePreview() {
  clearTimeout(previewTimer);
  previewTimer = setTimeout(async () => {
    const seq = ++previewSeq;
    const box = $('#preview');
    const expr = F.cron.value.trim();
    if (!expr) {
      box.replaceChildren(h('span', { class: 'muted' }, 'Enter a cron expression.'));
      return;
    }
    try {
      const p = await api('POST', '/api/cron/preview', { expr });
      if (seq !== previewSeq) return;
      if (!p.valid) {
        box.className = 'preview invalid';
        box.replaceChildren(h('span', null, p.error));
        return;
      }
      box.className = 'preview';
      box.replaceChildren(
        h('div', { class: 'muted small' }, `Next runs${p.timezone ? ` (${p.timezone})` : ''}:`),
        h('ol', null, p.next.map((t) => h('li', null, fmtTime(t)))));
    } catch (err) {
      if (seq === previewSeq) box.replaceChildren(h('span', { class: 'muted' }, err.message));
    }
  }, 250);
}

F.cron.addEventListener('input', updatePreview);
document.querySelectorAll('[data-cron]').forEach((b) => b.addEventListener('click', () => {
  F.cron.value = b.dataset.cron;
  updatePreview();
}));
$('#container-search').addEventListener('input', renderPicker);
$('#container-search').addEventListener('keydown', (e) => {
  if (e.key !== 'Enter') return;
  e.preventDefault();
  const raw = e.target.value.trim().replace(/^\//, '');
  if (!raw) return;
  const match = containers.find((c) => c.name === raw)
    || containers.filter((c) => !c.self && c.name.toLowerCase().includes(raw.toLowerCase())).at(0);
  if (match && match.self) return;
  if (match) addContainer(match.name);
  else if (NAME_RE.test(raw)) addContainer(raw);
  else return;
  e.target.value = '';
  renderPicker();
});
$('#cancel').addEventListener('click', () => editor.close());

form.addEventListener('submit', async (e) => {
  e.preventDefault();
  const body = {
    name: F.name.value,
    cron: F.cron.value,
    containers: selected,
    stopTimeoutSec: Number(F.stopTimeoutSec.value || 0),
    enabled: F.enabled.checked,
  };
  const save = $('#save');
  save.disabled = true;
  try {
    if (editing) await api('PUT', `/api/schedules/${editing.id}`, body);
    else await api('POST', '/api/schedules', body);
    editor.close();
    toast(`Saved ${body.name.trim()}`);
    await loadSchedules();
  } catch (err) {
    showError($('#editor-error'), err);
  } finally {
    save.disabled = false;
  }
});

// ---------- history drawer ----------

let historyFor = null;

async function openHistory(s) {
  historyFor = s;
  $('#history-name').textContent = s.name;
  $('#history').hidden = false;
  await renderHistory();
}

async function renderHistory() {
  if (!historyFor) return;
  const body = $('#history-body');
  try {
    const runs = await api('GET', `/api/schedules/${historyFor.id}/runs`);
    if (runs.length === 0) {
      body.replaceChildren(h('p', { class: 'muted' }, 'No runs yet.'));
      return;
    }
    body.replaceChildren(...runs.map((r) => {
      const ok = r.results.every((x) => x.ok);
      return h('section', { class: 'run' },
        h('div', { class: 'run-head' },
          h('span', { class: `badge ${ok ? 'ok' : 'fail'}` }, ok ? 'ok' : 'failed'),
          h('strong', null, fmtTime(r.startedAt)),
          h('span', { class: 'muted small' }, `${r.trigger} · ${fmtDuration(r.startedAt, r.finishedAt)}`)),
        h('ul', { class: 'results' }, r.results.map((x) => h('li', { class: x.ok ? 'ok' : 'fail' },
          h('span', { class: 'mark' }, x.ok ? '✓' : '✗'),
          h('span', { class: 'cname' }, x.container),
          x.error ? h('div', { class: 'err small' }, x.error) : null))));
    }));
  } catch (err) {
    body.replaceChildren(h('p', { class: 'banner error' }, err.message));
  }
}

$('#history-close').addEventListener('click', () => {
  $('#history').hidden = true;
  historyFor = null;
});
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && !$('#history').hidden && !editor.open) $('#history-close').click();
});

// ---------- start ----------

$('#new').addEventListener('click', () => openEditor(null));
$('#logout').addEventListener('click', async () => {
  try { await api('POST', '/logout'); } finally { location.href = '/login'; }
});

(async function init() {
  try {
    const me = await api('GET', '/api/me');
    timezone = me.timezone || '';
    $('#tz').textContent = timezone ? `Time zone: ${timezone}` : '';
    if (me.authEnabled) {
      $('#user').textContent = me.username;
      $('#logout').hidden = false;
    }
  } catch (err) {
    showError($('#error'), err);
  }
  await loadSchedules();
  setInterval(() => {
    if (document.hidden) return;
    loadSchedules();
    if (historyFor) renderHistory();
  }, REFRESH_MS);
}());
