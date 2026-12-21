'use strict';
const $ = (id) => document.getElementById(id);
const nodes = Object.fromEntries([...document.querySelectorAll('.node')].map((n) => [n.dataset.node, n]));
const fmt = new Intl.NumberFormat();
const ms = (v) => (v < 1 ? '<1 ms' : Math.round(v) + ' ms');
const calm = matchMedia('(prefers-reduced-motion: reduce)');

let state = null;       // last /api/state
let lists = { allow: [], block: [] };
let recent = [];        // lookups, newest first
let boot = 0, seq = 0;  // the daemon run we follow, and how far we have read
let picked = 'mac';
let traced = null;      // the last trace result, while it is on show
let busy = '';          // what an on/off change in progress is called
let powerError = '';
let drawn = 0;          // when the rows were last built
let held = false;       // rows changed while the pointer or focus was on them

if (new URLSearchParams(location.search).has('native')) {
  document.body.classList.add('native');
  // Empty areas drag the window, as in other Mac apps.
  document.addEventListener('mousedown', (e) => {
    if (e.button === 0 && !e.target.closest('button, input, .row, .empty, .notice, #ins-body')) window.webkit?.messageHandlers.drag?.postMessage(null);
  });
}

async function api(path, body) {
  const res = await fetch('/api/' + path, {
    method: body ? 'POST' : 'GET',
    headers: { 'X-Sinkhole': '1' },
    body: body && JSON.stringify(body),
  });
  const data = await res.json();
  if (!res.ok) throw new Error(data.error);
  return data;
}
const message = (e) => (e instanceof TypeError ? 'The app lost contact with its helper. Quit and reopen it.' : e.message);

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}
function button(label, about, onClick) {
  const b = el('button', 'btn quiet', label);
  b.type = 'button';
  b.setAttribute('aria-label', about);
  b.addEventListener('click', onClick);
  return b;
}

/* Polling: one request at a time, and none while the window is hidden. */
let timer = 0, polling = false;
async function poll() {
  clearTimeout(timer);
  if (polling || document.hidden) return;
  polling = true;
  try {
    const next = await api('state?since=' + seq);
    const fresh = takeRecent(next.daemon);
    state = next;
    render();
    if (fresh.length || Date.now() - drawn > 10000) renderBody(); // also keeps "6 s ago" honest
    flow(fresh);
  } catch (e) {
    state = null;
    render(message(e));
  } finally {
    polling = false;
    timer = setTimeout(poll, state && state.on ? 1000 : 2500);
  }
}
document.addEventListener('visibilitychange', () => { if (!document.hidden) { poll(); loadLists(); } });

/* Returns only lookups worth animating: not the backlog from the first read. */
function takeRecent(d) {
  if (!d) { boot = seq = 0; recent = []; return []; }
  const first = d.boot !== boot;
  if (first) {
    const stale = seq > 0;
    boot = d.boot; seq = 0; recent = [];
    if (stale) return []; // the service restarted: its numbering began again, so re-read from the start
  }
  if (!d.recent.length) return [];
  seq = d.recent[d.recent.length - 1].seq;
  recent = d.recent.slice().reverse().concat(recent).slice(0, 300);
  if (first) { renderBody(); return []; }
  return d.recent;
}

/* Rail and node labels */
const isBad = (s) => s === 'block' || s === 'block_cname';
const n = (k) => (state && state.counts && state.counts[k] ? state.counts[k].n : 0);
const mean = (k) => (state && state.counts && state.counts[k] ? state.counts[k].ms : 0);
const set = (e, text) => { if (e.textContent !== text) e.textContent = text; };
let shape = '';

function render(lost) {
  const s = state || {};
  const usable = s.on || (s.installed && s.running);
  const power = $('power');
  document.body.dataset.power = state ? (s.on ? 'on' : 'off') : 'unknown';
  power.setAttribute('aria-checked', String(!!s.on));
  power.setAttribute('aria-busy', String(!!busy));
  power.classList.toggle('busy', !!busy);
  power.disabled = !!busy || !usable;

  let title = 'Not available', sub = '', notice = powerError;
  if (busy) { title = busy; sub = 'Updating this Mac’s DNS settings.'; }
  else if (s.on) { title = 'Blocking is on'; sub = 'Ads and trackers are blocked on this Mac.'; }
  else if (usable) { title = 'Blocking is off'; sub = 'Click to block ads and trackers.'; }
  else if (state) { title = s.installed ? 'Service stopped' : 'Not set up yet'; sub = s.installed ? 'The background service isn’t running.' : 'Install the background service first.'; }
  if (lost) notice = lost;
  else if (!busy && !notice && s.on && !s.running) notice = 'The service has stopped answering, so websites may not load. Turn blocking off to get back online.';
  else if (!busy && !notice && s.on && s.systemDNS && s.systemDNS !== '127.0.0.1') notice = 'macOS is using ' + s.systemDNS + ' instead, usually because of a VPN. Lookups are skipping the sinkhole.';
  set($('power-title'), title);
  set($('power-sub'), sub);
  set($('notice'), notice);
  $('notice').hidden = !notice;

  const bad = n('block') + n('block_cname');
  const all = Object.values(s.counts || {}).reduce((t, c) => t + c.n, 0);
  set($('t-all'), fmt.format(all));
  set($('t-blocked'), fmt.format(bad) + (all ? ' (' + Math.round((bad / all) * 100) + '%)' : ''));
  set($('t-cache'), fmt.format(n('cache')));

  const label = (k, text) => set(nodes[k].querySelector('small'), text);
  label('mac', s.on ? 'Protected' : 'Not protected');
  label('allow', lists.allow.length + (lists.allow.length === 1 ? ' domain' : ' domains'));
  label('block', s.daemon ? fmt.format(s.daemon.blocklist + lists.block.length) : '');
  label('cache', n('cache') ? ms(mean('cache')) : '');
  label('quad9', n('upstream') ? ms(mean('upstream')) : '');
  label('blocked', fmt.format(bad));
  label('router', s.on ? 'Bypassed' : s.systemDNS || '');
  if (!state) for (const k in nodes) label(k, '');

  // Rebuild the parts that depend on the service's shape only when it changes.
  const now = [s.on, s.running, s.installed, !!s.daemon, s.daemon && s.daemon.custom, s.systemDNS].join();
  if (now !== shape) { shape = now; paintEdges(); renderInspector(); }
  if (!document.body.classList.contains('ready')) {
    void document.body.offsetWidth; // settle the first state before transitions are allowed
    document.body.classList.add('ready');
  }
}

/* The diagram */
const NS = 'http://www.w3.org/2000/svg';
const LINKS = ['mac-allow', 'allow-block', 'allow-cache', 'block-cache', 'cache-quad9', 'block-blocked', 'quad9-blocked', 'mac-router'];
const lines = {};
for (const k of LINKS) {
  lines[k] = document.createElementNS(NS, 'path');
  $('edges').append(lines[k]);
}
lines['quad9-blocked'].classList.add('alias');

function layout() {
  const box = $('stage').getBoundingClientRect();
  const r = {};
  for (const k in nodes) {
    const b = nodes[k].querySelector('.disc').getBoundingClientRect();
    const x = b.left - box.left, y = b.top - box.top;
    r[k] = { l: x, r: x + b.width, t: y, b: y + b.height, x: x + b.width / 2, y: y + b.height / 2, top: nodes[k].getBoundingClientRect().top - box.top };
  }
  for (const k of LINKS) {
    const [from, to] = k.split('-').map((id) => r[id]);
    let d;
    if (k === 'allow-cache') { // the shortcut round the blocklist, over the labels
      const top = from.top - 6, up = Math.max(4, top - 44);
      d = `M${from.x} ${top}C${from.x} ${up} ${to.x} ${up} ${to.x} ${top}`;
    } else if (k === 'quad9-blocked') d = `M${from.x} ${from.b}C${from.x} ${to.y} ${from.x} ${to.y} ${to.x} ${to.y}`;
    else if (k === 'block-blocked') d = `M${from.x} ${from.b}L${to.x} ${to.y}`; // both end inside the hole
    else if (k === 'mac-router') d = `M${from.x} ${from.b}L${to.x} ${to.t}`;
    else d = `M${from.r} ${from.y}L${to.l} ${to.y}`;
    lines[k].setAttribute('d', d);
  }
}
new ResizeObserver(layout).observe($('stage'));

function route(l) {
  const path = ['mac-allow'];
  if (l.status === 'block') return path.concat('allow-block', 'block-blocked');
  if (l.allowed) path.push('allow-cache'); else path.push('allow-block', 'block-cache');
  if (l.status !== 'cache') path.push('cache-quad9');
  if (l.status === 'block_cname') path.push('quad9-blocked');
  return path;
}

function paintEdges() {
  const on = !!(state && state.on);
  const hit = traced && traced.status ? route(traced) : null;
  for (const k of LINKS) {
    const c = lines[k].classList;
    c.toggle('hit', !!hit && hit.includes(k));
    c.toggle('bad', !!hit && isBad(traced.status));
    c.toggle('live', !hit && !on && k === 'mac-router');
    c.toggle('quiet', hit ? !hit.includes(k) : on === (k === 'mac-router'));
  }
  for (const k in nodes) {
    const used = hit ? hit.some((e) => e.split('-').includes(k)) : k === 'mac' || on === (k !== 'router');
    nodes[k].classList.toggle('dim', !used);
  }
}

function flow(fresh) {
  if (calm.matches || traced || !$('pulses').animate) return;
  const some = fresh.slice(-6); // a page load can make dozens; six show the shape without the noise
  some.forEach((l, i) => {
    if ($('pulses').childElementCount > 11) return;
    const path = route(l);
    const p = el('i', isBad(l.status) ? 'pulse bad' : 'pulse');
    p.style.offsetPath = `path("${path.map((k, j) => { const d = lines[k].getAttribute('d'); return j ? 'L' + d.slice(1) : d; }).join('')}")`;
    $('pulses').append(p);
    p.animate([{ offsetDistance: '0%', opacity: 0 }, { opacity: 1, offset: 0.1 }, { opacity: 1, transform: 'none', offset: 0.88 }, { offsetDistance: '100%', opacity: 0, transform: isBad(l.status) ? 'scale(0.2)' : 'none' }],
      { duration: 420 + path.length * 230, delay: i * 140, easing: 'ease-in-out', fill: 'both' }).onfinish = () => p.remove();
  });
}

/* The inspector */
const ABOUT = {
  mac: ['This Mac', () => (state && state.on ? 'Every lookup your apps make starts here and goes through the sinkhole.' : 'Lookups go straight to your network’s DNS while blocking is off.')],
  allow: ['Allowlist', () => 'Domains here are never blocked, subdomains included. Add one when a site breaks.'],
  block: ['Blocklist', () => (state && state.daemon ? fmt.format(state.daemon.blocklist) + ' domains from the downloaded blocklist, refreshed daily. ' : '') + 'Add your own below; subdomains are included.'],
  cache: ['Cache', () => 'Answers seen recently come from memory until they expire.' + (state && state.daemon ? ' Holding ' + fmt.format(state.daemon.cached) + ' now.' : '')],
  quad9: ['Quad9', () => 'Names that aren’t blocked or cached are looked up over an encrypted connection, so your network can’t read them.'],
  blocked: ['Blocked', () => 'These lookups got a dead address. If a site broke, allow the name it needs.'],
  router: ['Network DNS', () => (state && state.on ? 'Not used while blocking is on.' : 'Your network’s own DNS' + (state && state.systemDNS ? ' at ' + state.systemDNS : '') + ' answers while blocking is off. Nothing is filtered.')],
};
const KEEP = {
  mac: () => true,
  cache: (l) => l.status === 'cache',
  quad9: (l) => l.status === 'upstream' || l.status === 'upstream_error' || l.status === 'block_cname',
  blocked: (l) => isBad(l.status),
};

function renderInspector() {
  for (const k in nodes) nodes[k].setAttribute('aria-pressed', String(!traced && k === picked));
  $('ins-close').hidden = !traced;
  const editable = !traced && (picked === 'allow' || (picked === 'block' && !!(state && state.daemon && state.daemon.custom)));
  $('add').hidden = !editable;
  if (editable) $('add-name').setAttribute('aria-label', picked === 'allow' ? 'Domain to allow' : 'Domain to block');
  if (traced) {
    set($('ins-title'), traced.name);
    set($('ins-about'), verdict(traced));
  } else {
    set($('ins-title'), ABOUT[picked][0]);
    set($('ins-about'), ABOUT[picked][1]());
  }
  renderBody(true);
}

/* Rows stay put while the pointer or keyboard focus is on them, so a click never lands on the wrong name. */
function renderBody(force) {
  const body = $('ins-body');
  if (!force && (traced || !KEEP[picked])) return;
  if (!force && (body.matches(':hover') || body.contains(document.activeElement))) { held = true; return; }
  held = false;
  drawn = Date.now();
  const top = body.scrollTop;
  body.replaceChildren(...(traced ? traceView() : KEEP[picked] ? lookupsView() : picked === 'router' ? [] : listView()));
  body.scrollTop = force ? 0 : top;
}
const release = () => { if (held) setTimeout(() => renderBody()); };
$('ins-body').addEventListener('pointerleave', release);
$('ins-body').addEventListener('focusout', release);

function setupNote() {
  const box = el('div', 'empty');
  const old = state && state.running;
  box.append(el('b', '', old ? 'Update the background service' : 'Set up the background service'),
    old ? 'The one installed is older than this app. Updating it adds the live view and your own blocklist.' : 'It answers DNS lookups on this Mac. You only do this once.',
    ' Run this in the project folder; it asks for your password.');
  const row = el('div', 'cmd');
  const cmd = 'make laptop-install';
  row.append(el('code', '', cmd), button('Copy', 'Copy the command', () =>
    navigator.clipboard.writeText(cmd).then(() => toast('Copied.'), () => toast('Couldn’t copy. Select the command instead.'))));
  box.append(row);
  return box;
}

function note(title, text) {
  const box = el('div', 'empty');
  box.append(el('b', '', title), text);
  return box;
}

function ago(at) {
  const s = Math.max(0, Math.round((Date.now() - at) / 1000));
  return s < 5 ? 'now' : s < 60 ? s + ' s ago' : s < 3600 ? Math.floor(s / 60) + ' min ago' : Math.floor(s / 3600) + ' h ago';
}

function lookupsView() {
  if (!state) return [];
  if (!state.daemon) return state.installed && !state.running ? [note('No live lookups', 'The background service isn’t running. Run make laptop-install in the project folder to start it again.')] : [setupNote()];
  const seen = new Map(); // one row per name and outcome; a page asks for A, AAAA and HTTPS at once
  for (const l of recent) {
    if (!KEEP[picked](l)) continue;
    const key = l.name + ' ' + isBad(l.status);
    const g = seen.get(key);
    if (g) g.count++; else seen.set(key, { ...l, count: 1 });
  }
  if (!seen.size) return [note('No lookups yet', state.on ? 'Open a website and they appear here within a second.' : 'Turn blocking on, then open a website.')];
  const ul = el('ul');
  for (const l of seen.values()) {
    const li = el('li', 'row'), bad = isBad(l.status), name = el('div', 'name');
    const text = el('span', '', l.name);
    text.title = l.name;
    name.append(text);
    if (l.cname) name.append(el('span', 'why', 'Alias of ' + l.cname));
    li.append(el('span', bad ? 'tag bad' : 'tag', bad ? 'Blocked' : l.status === 'upstream_error' ? 'Failed' : l.allowed ? 'Allowed' : 'Passed'), name,
      el('span', 'meta', (l.count > 1 ? l.count + ' times, ' : '') + ago(l.at)));
    const act = action(l.name, bad);
    if (act) li.append(act);
    ul.append(li);
  }
  return [ul];
}

const covers = (list, name) => list.find((e) => { const d = e.replace(/^(\|\||\*\.)/, '').replace(/\^$/, ''); return name === d || name.endsWith('.' + d); });

function action(name, bad) {
  if (bad) return covers(lists.allow, name) ? el('span', 'meta', 'Now allowed') : button('Allow', 'Allow ' + name, () => edit('allow', { add: name }));
  if (!state || !state.daemon || !state.daemon.custom || !name.includes('.')) return null;
  return covers(lists.block, name) && !covers(lists.allow, name) ? el('span', 'meta', 'Now blocked') : button('Block', 'Block ' + name, () => edit('block', { add: name }));
}

function listView() {
  if (picked === 'block' && !(state && state.daemon && state.daemon.custom)) return state ? [setupNote()] : [];
  const items = lists[picked];
  if (!items.length) return [picked === 'allow' ? note('Nothing allowed yet', 'If a site stops working, find the name it needs under Blocked and allow it.') : note('No domains of your own', 'The downloaded blocklist still applies.')];
  const ul = el('ul');
  for (const d of items.slice().reverse()) {
    const li = el('li', 'row'), name = el('div', 'name');
    name.append(el('span', '', d));
    li.append(name, button('Remove', 'Remove ' + d, () => edit(picked, { remove: d })));
    ul.append(li);
  }
  return [ul];
}

/* List edits */
async function loadLists() {
  try { lists = await api('lists'); } catch { return; }
  if (state) render();
  if (!traced && !KEEP[picked]) renderBody();
}

async function edit(list, change, quiet) {
  const name = change.add || change.remove;
  const before = { allow: lists.allow.includes(name), block: lists.block.includes(name) };
  try {
    await api('lists/' + list, change);
    lists = await api('lists');
  } catch (e) {
    toast(message(e));
    return message(e);
  }
  if (state) render();
  renderBody(true);
  if (document.activeElement === document.body) $('ins-body').focus({ preventScroll: true });
  if (traced) setTimeout(() => { if (traced && traced.name === name) trace(name); }, 2600); // the service re-reads lists every 2 s
  if (quiet) return '';
  const over = list === 'block' && change.add && covers(lists.allow, name);
  const other = list === 'allow' ? 'block' : 'allow';
  const undo = change.add
    ? async () => { await edit(list, { remove: name }, true); if (before[other]) await edit(other, { add: name }, true); toast('Undone.'); }
    : async () => { await edit(list, { add: name }, true); toast('Undone.'); };
  toast(over ? name + ' still passes, because ' + over + ' is on your allowlist.'
    : change.remove ? 'Removed ' + name + '.' : (list === 'allow' ? 'Allowed ' : 'Blocked ') + name + '. Reload the page in a few seconds.', before[list] && change.add ? null : undo);
  return '';
}

$('add').addEventListener('submit', async (e) => {
  e.preventDefault();
  const input = $('add-name'), send = $('add').querySelector('button');
  if (send.disabled) return;
  const name = tidy(input.value);
  let error = name ? '' : 'Enter a domain, like example.com.';
  if (name) {
    send.disabled = true;
    error = await edit(picked, { add: name });
    send.disabled = false;
  }
  $('add-error').textContent = error;
  input.setAttribute('aria-invalid', String(!!error));
  if (!error) input.value = '';
  input.focus();
});
$('add-name').addEventListener('input', () => { $('add-error').textContent = ''; $('add-name').removeAttribute('aria-invalid'); });

/* Lets people paste a link or an accented name; the server still checks the result. */
function tidy(raw) {
  const s = raw.trim().replace(/^\*\./, '');
  if (!s) return '';
  try { return new URL(/^[a-z][a-z0-9+.-]*:\/\//i.test(s) ? s : 'http://' + s).hostname || s; } catch { return s; }
}

/* Tracing */
function verdict(t) {
  if (t.status === 'block') return 'Blocked. Apps get a dead address, so nothing loads from it.';
  if (t.status === 'block_cname') return 'Blocked. It is an alias of ' + t.cname + ', which is on the blocklist.';
  if (t.rcode === 'NXDOMAIN') return 'Not blocked, but no such domain exists.';
  if (t.rcode !== 'NOERROR') return 'Not blocked, but the lookup failed. Check your internet connection.';
  return t.answers.length ? 'Not blocked. It resolves normally.' : 'Not blocked, but it has no IPv4 address.';
}

function traceView() {
  const t = traced, bad = isBad(t.status), out = [];
  if (t.status) {
    const ol = el('ol', 'steps');
    const step = (name, text, stop) => { const li = el('li', 'row'); li.append(el('b', stop ? 'bad' : '', name), el('span', '', text)); ol.append(li); };
    step('Allowlist', t.allowed ? 'Match, so the blocklist is skipped' : 'No match');
    if (!t.allowed) step('Blocklist', t.status === 'block' ? (covers(lists.block, t.name) ? 'Match in your own domains' : 'Match in the blocklist') : 'No match', t.status === 'block');
    if (t.status !== 'block') step('Cache', t.status === 'cache' ? 'Answered from memory' : 'Not cached');
    if (t.status !== 'block' && t.status !== 'cache') step('Quad9', t.status === 'block_cname' ? 'Points to ' + t.cname + ', so it is blocked' : t.status === 'upstream_error' ? 'No answer' : 'Answered in ' + ms(t.us / 1000), t.status === 'block_cname');
    if (t.answers.length && !bad) step('Answer', t.answers.join(', '));
    out.push(ol);
  } else out.push(setupNote());
  const act = action(t.name, bad);
  if (act) out.push(act);
  return out;
}

async function trace(name) {
  const send = $('trace').querySelector('button');
  send.disabled = true;
  try {
    const t = await api('trace?name=' + encodeURIComponent(name));
    traced = t;
    paintEdges();
    renderInspector();
  } catch (e) {
    toast(message(e));
  } finally {
    send.disabled = false;
  }
}
function clearTrace() {
  if (!traced) return;
  traced = null;
  paintEdges();
}
$('trace').addEventListener('submit', (e) => {
  e.preventDefault();
  if ($('trace').querySelector('button').disabled) return;
  const name = tidy($('trace-name').value);
  if (name) trace(name); else $('trace-name').focus();
});
function closeTrace() { clearTrace(); $('trace-name').value = ''; renderInspector(); $('trace-name').focus(); }
$('ins-close').addEventListener('click', closeTrace);
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && traced) closeTrace(); });

for (const k in nodes) nodes[k].addEventListener('click', () => {
  clearTrace();
  picked = k;
  $('add-name').value = $('add-error').textContent = '';
  $('add-name').removeAttribute('aria-invalid');
  renderInspector();
});

/* Power */
$('power').addEventListener('click', async (e) => {
  if (busy || !state) return;
  const on = !state.on;
  busy = on ? 'Turning on…' : 'Turning off…'; powerError = '';
  render();
  try { await api('power', { on }); } catch (e) { powerError = message(e); }
  // Show what macOS ended up with, not what we asked for.
  try { const now = await api('state?since=' + seq); takeRecent(now.daemon); state = now; } catch { /* the next poll reports it */ }
  busy = '';
  render();
  if (!e.detail && document.activeElement === document.body) $('power').focus({ preventScroll: true }); // keyboard use only
  poll();
});

let toastTimer = 0;
function toast(text, undo) {
  const t = $('toast'), b = t.querySelector('button');
  t.firstElementChild.textContent = text;
  b.hidden = !undo;
  b.onclick = undo ? () => { b.onclick = null; undo(); } : null;
  t.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.remove('show'), undo ? 7000 : 4000);
}

layout();
renderInspector();
loadLists();
poll();
