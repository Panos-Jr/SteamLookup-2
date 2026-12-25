'use strict';
/* ---- bridge: the desktop shell, or the development server in a browser ---- */
const native = !!(window.go && window.go.main);
const api = new Proxy({}, { get: (_, m) => (...a) => native ? window.go.main.App[m](...a)
  : fetch('/call/' + m, { method: 'POST', body: JSON.stringify(a) }).then(async r => { if (!r.ok) throw (await r.text()).trim(); return r.json(); }) });
const handlers = {};
const on = (ev, fn) => { handlers[ev] = fn; if (native) window.runtime.EventsOn(ev, fn); };
if (!native) new EventSource('/events').onmessage = e => { const m = JSON.parse(e.data); handlers[m.event]?.(m.data); };
const openURL = u => native ? api.OpenURL(u) : window.open(u, '_blank', 'noopener');
const copy = async t => { native ? await window.runtime.ClipboardSetText(t) : await navigator.clipboard.writeText(t); };

/* ---- helpers ---- */
const $ = s => document.querySelector(s);
/* All text goes in as text nodes, so nothing from the web can become markup. */
function h(tag, props, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'class') e.className = v;
    else e.setAttribute(k, v === true ? '' : v);
  }
  for (const c of kids.flat()) if (c != null && c !== false) e.append(c);
  return e;
}
const fmtDate = s => { const d = new Date(s); return isNaN(d) ? '' : d.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric' }); };
const ago = s => { const m = (Date.now() - new Date(s)) / 6e4; return isNaN(m) ? '' : m < 2 ? 'just now' : m < 60 ? `${m | 0} min ago` : m < 1440 ? `${m / 60 | 0} h ago` : fmtDate(s); };
const errText = e => String(e?.message || e || 'Something went wrong').replace(/^[a-z](?!\S*\.\S)/, c => c.toUpperCase());
let toastT;
const toast = t => { const e = $('#toast'); e.textContent = t; e.classList.add('on'); clearTimeout(toastT); toastT = setTimeout(() => e.classList.remove('on'), 2400); };
const imgFor = id => `https://shared.fastly.steamstatic.com/store_item_assets/steam/apps/${id}/capsule_231x87.jpg`;
const img = (src, cls) => h('img', { src, alt: '', class: cls, loading: 'lazy', decoding: 'async', onerror: e => e.target.replaceWith(h('span', { class: 'ph' })) });
const LABEL = { present: ['Denuvo', 'k-antitamper'], removed: ['Denuvo removed', 'k-removed'], aderow: ['Aderow', 'k-antitamper'] };
const KEYPAGE = 'https://hubcapmanifest.com/api-keys/stats';

/* ---- state ---- */
const S = { view: 'browse', term: '', feed: 'topsellers', sort: '', tags: new Set(), start: 0, total: 0, busy: false, req: 0,
  cur: 0, curWiki: '', rep: null, denuvo: null, dfilter: 'all', lib: null, scan: new Map(), imgs: {}, saves: null, sav: null, hist: null, adding: false,
  watch: { items: [], changes: [], library: true },
  settings: null, sources: null, sourcesBusy: false, manifest: null, toolsMsg: '', hstats: null, hstatsBusy: false,
  ostAssets: undefined, ostState: null, toolsApplying: false, applied: null, appliedBusy: 0, appliedFilter: '' };
const TAGS = [['Action', 19], ['Adventure', 21], ['RPG', 122], ['Shooter', 1774], ['Strategy', 9], ['Simulation', 599], ['Puzzle', 1664], ['Racing', 699], ['Sports', 701],
  ['Horror', 1667], ['Open world', 1695], ['Survival', 1662], ['Single-player', 4182], ['Multiplayer', 3859], ['Co-op', 1685], ['Local co-op', 3841], ['Split screen', 10816]];
let showTags = false;

/* ---- left side ---- */
const status = t => { $('#status').textContent = t; };
function row(id, name, sub, badge, src, click) {
  const l = badge && LABEL[badge];
  return h('button', { class: 'item' + (src ? '' : ' noimg'), 'data-id': id, 'aria-current': String(id === S.cur), onclick: click || (() => select(id, name)) },
    src && img(src), h('span', { style: 'min-width:0' }, h('b', { title: name }, name || `App ${id}`), h('small', {}, l && h('span', { class: 'mark ' + l[1] }, l[0]), sub || '')));
}
function wikiRow(hit) {
  return h('button', { class: 'item noimg', 'data-wiki': hit.title, 'aria-current': String(hit.title === S.curWiki),
    onclick: () => selectWiki(hit) },
    h('span', { style: 'min-width:0' },
      h('b', { title: hit.title }, hit.title),
      h('small', {}, hit.snippet)));
}
function sourcesLinkRow(term) {
  return h('div', { style: 'padding:10px 8px 4px' },
    h('button', { class: 'link', onclick: () => findSourcesForTerm(term) }, `Find download sources for “${term}”`));
}
/* Every tab keeps its own search, list position and open page. */
const mem = {};
function leave() {
  const b = $('#list');
  mem[S.view] = { term: S.term, top: b.scrollTop, cur: S.cur, curWiki: S.curWiki, sav: S.sav, rep: S.rep, y: $('#detail').scrollTop, open: document.body.classList.contains('open'),
    rows: S.view === 'browse' && !S.busy && b.querySelector('.item') ? [...b.children] : null, start: S.start, total: S.total, note: $('#status').textContent };
}
async function switchTo(v) {
  leave();
  const m = mem[v] || { term: '', top: 0, cur: 0, curWiki: '', sav: v === 'saves' ? 0 : null };
  S.adding = false; S.term = m.term; $('#q').value = m.term;
  setView(v, m);
  document.body.classList.toggle('open', !!m.open && !!(m.cur || m.sav || m.curWiki));
  if (v === 'tools') document.body.classList.add('open');
  S.cur = m.cur; S.curWiki = m.curWiki || ''; S.sav = m.sav; S.rep = m.rep; S.hist = null;
  if (v === 'nonsteam') {
    if (m.curWiki) {
      if (m.rep?.verdict?.final) draw(m.rep);
      else if (m.rep) { draw(m.rep); if (!m.rep.sourcesOnly) api.LookupWiki(m.curWiki); }
      else { S.rep = stubWiki(m.curWiki); draw(S.rep); api.LookupWiki(m.curWiki); }
      if (!m.open) document.body.classList.remove('open');
    } else welcomeWiki();
  } else if (m.cur) {
    if (m.rep?.verdict.final) draw(m.rep); else select(m.cur, m.rep?.name);
    if (!m.open) document.body.classList.remove('open');
  } else if (m.sav != null) {
    S.saves ||= await api.SavesView();
    if (S.view === v) { drawTools(); drawSave(); }
  } else await welcome();
  if (S.view === v) {
    $('#detail').scrollTop = m.y || 0;
    document.querySelectorAll('.item').forEach(e => {
      if (e.dataset.wiki) e.setAttribute('aria-current', e.dataset.wiki === S.curWiki);
      else e.setAttribute('aria-current', String(+e.dataset.id === (S.cur || S.sav)));
    });
  }
}
function setView(v, m) {
  S.view = v; S.req++; S.busy = false;
  document.querySelectorAll('#tabs button').forEach(b => { b.setAttribute('aria-selected', b.dataset.view === v); b.tabIndex = b.dataset.view === v ? 0 : -1; });
  $('#q').placeholder = v === 'nonsteam' ? 'Search PCGamingWiki by game name' : (v === 'browse' ? 'Game name, app ID or Steam link' : 'Filter this list');
  $('#list').classList.remove('stale'); drawTools();
  if (m?.rows) { S.start = m.start; S.total = m.total; $('#list').replaceChildren(...m.rows); $('#list').scrollTop = m.top; status(m.note); return; }
  const p = refresh();
  if (m?.top) Promise.resolve(p).then(() => { if (S.view === v) $('#list').scrollTop = m.top; });
}
function refresh() { $('#list').scrollTop = 0; return ({ browse: () => browse(true), denuvo: drawDenuvo, installed: drawInstalled, saves: drawSaves, tools: drawToolsView, nonsteam: () => wikiSearch(true) })[S.view](); }

function pick(opts, val, label, fn) {
  const s = h('select', { 'aria-label': label, onchange: e => fn(e.target.value) }, opts.map(([v, t]) => h('option', { value: v, selected: v === val }, t)));
  return s;
}
function drawTools() {
  const t = $('#tools');
  if (S.view === 'tools') { t.replaceChildren(); return; }
  if (S.view === 'nonsteam') { t.replaceChildren(h('button', { class: 'primary', onclick: searchNonSteam }, 'Search')); return; }
  if (S.view === 'browse') t.replaceChildren(
    ...(S.term ? [] : [pick([['topsellers', 'Top sellers'], ['popularnew', 'New and popular'], ['comingsoon', 'Coming soon'], ['', 'All games']], S.feed, 'Which games', v => { S.feed = v; refresh(); })]),
    pick([['', 'Default order'], ['released', 'Newest first'], ['reviews', 'Best reviewed'], ['name', 'By name']], S.sort, 'Order', v => { S.sort = v; refresh(); }),
    h('button', { 'aria-expanded': String(showTags), onclick: () => { showTags = !showTags; drawTools(); } }, S.tags.size ? `Genres (${S.tags.size})` : 'Genres'),
    ...(showTags ? [h('div', { class: 'tags' }, [...TAGS].map(([n, id]) => h('button', { 'aria-pressed': String(S.tags.has(id)), onclick: () => { S.tags.has(id) ? S.tags.delete(id) : S.tags.add(id); drawTools(); refresh(); } }, n)),
      S.tags.size > 0 && h('button', { class: 'link', onclick: () => { S.tags.clear(); drawTools(); refresh(); } }, 'Clear genres'))] : []));
  else if (S.view === 'denuvo') t.replaceChildren(pick([['all', 'All tracked games'], ['present', 'Uses Denuvo'], ['removed', 'Denuvo removed'], ['watched', 'My watchlist']], S.dfilter, 'Show', v => { S.dfilter = v; refresh(); }));
  else if (S.view === 'saves') t.replaceChildren(h('button', { 'aria-pressed': String(S.adding), onclick: () => { S.adding = !S.adding; drawTools(); drawSaves(); } }, S.adding ? 'Cancel adding' : 'Add a game'),
    h('button', { disabled: !S.saves?.signedIn, onclick: () => api.SaveCheck(0) }, 'Check all'));
  else t.replaceChildren(h('button', { id: 'scanall', disabled: !S.lib?.games.length, onclick: scanAll }, 'Check all installed games'));
}

async function browse(reset) {
  if (reset) { S.start = 0; S.total = 0; S.req++; }
  else if (S.busy || S.start >= S.total) return;
  const req = S.req; S.busy = true;
  if (reset) { status(S.term ? 'Searching…' : 'Loading games…'); $('#list').classList.add('stale'); }
  try {
    const r = await api.Search({ term: S.term, feed: S.feed, sort: S.sort, tags: [...S.tags], start: S.start, count: 50 });
    if (req !== S.req || S.view !== 'browse') return;
    const box = $('#list'), have = reset ? new Set() : new Set([...box.children].map(e => +e.dataset.id));
    if (reset) box.replaceChildren();
    if (reset && r.directId && !r.items.some(i => i.appid === r.directId)) box.append(row(r.directId, `Open app ID ${r.directId}`, 'Go straight to this app', null, imgFor(r.directId)));
    box.append(...r.items.filter(i => !have.has(i.appid)).map(i => row(i.appid, i.name, i.released || i.review || '', r.badges[i.appid], i.image)));
    S.total = r.total; S.start += 50;
    status(r.total ? `${r.total.toLocaleString()} ${r.total === 1 ? 'game' : 'games'}${r.stale ? ', from an earlier visit (Steam is not answering)' : ''}` : r.directId ? '' : `No games found${S.term ? ` for “${S.term}”` : ''}. Check the spelling or paste the store link.`);
    if (reset && r.directId && /[/:]/.test(S.term)) select(r.directId, '');
  } catch (e) {
    if (req === S.req) { status(''); if (reset) $('#list').replaceChildren(h('div', { style: 'padding:8px' }, h('p', {}, 'The Steam store could not be reached. ' + errText(e) + '.'), h('p', { style: 'margin-top:10px' }, h('button', { onclick: () => browse(true) }, 'Try again')))); }
  } finally { if (req === S.req) { S.busy = false; $('#list').classList.remove('stale'); } }
}
const match = n => !S.term || (n || '').toLowerCase().includes(S.term.toLowerCase());
async function drawDenuvo(reload) {
  if (!S.denuvo || reload) S.denuvo = await api.DenuvoList();
  if (S.view !== 'denuvo') return;
  if (S.dfilter === 'watched') {
    const l = S.watch.items.filter(i => match(i.name));
    $('#list').replaceChildren(...l.map(i => row(i.appid, i.name, i.state ? '' : 'No Denuvo', i.state, S.imgs[i.appid]?.s || S.denuvo.items.find(d => d.appid === i.appid)?.image || imgFor(i.appid))));
    status(l.length ? `${l.length} ${l.length === 1 ? 'game' : 'games'} on your watchlist` : 'Open a game and choose “Watch for Denuvo” to add it here.');
    const miss = l.map(i => i.appid).filter(i => !(i in S.imgs));
    if (miss.length) { miss.forEach(i => { S.imgs[i] = {}; }); api.Images(miss).then(m => { Object.assign(S.imgs, m); if (S.view === 'denuvo') drawDenuvo(); }).catch(() => {}); }
    return;
  }
  const l = S.denuvo.items.filter(i => (S.dfilter === 'all' || i.state === S.dfilter) && match(i.name));
  $('#list').replaceChildren(...l.map(i => row(i.appid, i.name, i.date ? fmtDate(i.date) : '', i.state, i.image || imgFor(i.appid))));
  status(`${l.length} ${l.length === 1 ? 'game' : 'games'}, list from ${ago(S.denuvo.at)}`);
}
async function drawInstalled(reload) {
  if (!S.lib || reload !== false) { if (!S.lib) status('Looking for installed games…'); S.lib = await api.Installed(); loadImages(); if (S.view === 'installed') drawTools(); }
  if (S.view !== 'installed') return;
  const box = $('#list');
  if (!S.lib.steamDir) { status(''); box.replaceChildren(h('div', { style: 'padding:8px' }, h('p', {}, 'Steam was not found on this PC.'), h('p', { style: 'margin-top:10px' }, h('button', { onclick: openSettings }, 'Choose the Steam folder')))); return; }
  const l = S.lib.games.filter(g => match(g.name));
  box.replaceChildren(...l.map(g => installedRow(g)));
  status(`${l.length} installed ${l.length === 1 ? 'game' : 'games'}`);
}
async function loadImages() {
  const need = S.lib.games.map(g => g.appid).filter(i => !S.imgs[i]);
  if (!need.length) return;
  try { Object.assign(S.imgs, await api.Images(need)); } catch { return; }
  if (S.view === 'installed') drawInstalled(false);
}
function installedRow(g) {
  const s = S.scan.get(g.appid);
  const r = row(g.appid, g.name, s ? [s.title, ...(s.ac || [])].join(', ') : '', null, S.imgs[g.appid]?.s || imgFor(g.appid));
  if (s) r.querySelector('small').prepend(h('span', { class: 'mark k-' + s.verdict, style: 'width:10px;height:10px;padding:0;line-height:1' }));
  if (s) r.title = s.error || s.detail;
  return r;
}
function scanAll() { S.scan.clear(); $('#scanall').disabled = true; status('Checking files…'); api.ScanInstalled(); }
on('scan', s => {
  S.scan.set(s.appid, s);
  if (S.view !== 'installed') return;
  const g = S.lib?.games.find(g => g.appid === s.appid), old = $(`#list [data-id="${s.appid}"]`);
  if (g && old) old.replaceWith(installedRow(g));
  const fin = s.done === s.total;
  status(fin ? `Checked ${s.total} games` : `Checked ${s.done} of ${s.total}…`);
  if (fin && $('#scanall')) $('#scanall').disabled = false;
});
on('tracker', () => { S.denuvo = null; if (S.view === 'denuvo') drawDenuvo(true); if (!S.cur && S.sav == null) welcome(); });

/* ---- Non-Steam (PCGamingWiki) ---- */
function searchNonSteam() {
  const newTerm = $('#q').value.trim();
  if (newTerm !== S.term) {
    // A new term: clear the previous detail so old results don't linger.
    S.curWiki = ''; S.rep = null; S.sources = null;
    welcomeWiki();
  }
  S.term = newTerm;
  $('#list').scrollTop = 0;
  wikiSearch(true);
}
async function wikiSearch(reset) {
  if (S.view !== 'nonsteam') return;
  const term = S.term.trim();
  if (!term) {
    $('#list').replaceChildren();
    status('Type a game name, then press Search');
    if (!S.curWiki) welcomeWiki();
    return;
  }
  if (reset) { $('#list').classList.add('stale'); status('Searching PCGamingWiki…'); }
  try {
    const hits = await api.SearchWiki(term);
    if (S.view !== 'nonsteam') return;
    if (hits.length === 0) {
      $('#list').replaceChildren(h('div', { style: 'padding:8px' },
        h('p', {}, `“${term}” was not found on PCGamingWiki, so there is no DRM information for it.`),
        h('p', { class: 'muted', style: 'margin-top:6px' }, 'Try a shorter name, or the exact title of the game.'),
        h('div', { style: 'margin-top:12px' }, h('button', { class: 'link', onclick: () => findSourcesForTerm(term) }, `Find download sources for “${term}”`))));
      status(`No DRM information for “${term}”`);
    } else {
      $('#list').replaceChildren(...hits.map(wikiRow), sourcesLinkRow(term));
      status(`${hits.length} ${hits.length === 1 ? 'match' : 'matches'}`);
    }
  } catch (e) {
    if (S.view !== 'nonsteam') return;
    $('#list').replaceChildren(h('div', { style: 'padding:8px' },
      h('p', {}, 'PCGamingWiki could not be reached. ' + errText(e) + '.'),
      h('p', { style: 'margin-top:10px' }, h('button', { onclick: () => wikiSearch(true) }, 'Try again'))));
    status('');
  } finally {
    if (S.view === 'nonsteam') $('#list').classList.remove('stale');
  }
}
function selectWiki(hit) {
  if (S.curWiki !== hit.title) { S.sources = null; S.sourcesBusy = false; S.manifest = null; }
  S.cur = 0; S.sav = null; S.curWiki = hit.title;
  S.rep = stubWiki(hit.title);
  document.querySelectorAll('.item').forEach(e => {
    if (e.dataset.wiki) e.setAttribute('aria-current', e.dataset.wiki === hit.title);
    else e.setAttribute('aria-current', false);
  });
  document.body.classList.add('open');
  $('#detail').scrollTop = 0;
  draw(S.rep);
  api.LookupWiki(hit.title);
}
async function findSourcesForTerm(term) {
  if (S.sourcesBusy) return;
  S.cur = 0; S.sav = null; S.curWiki = term;
  S.sources = null; S.sourcesBusy = false; S.manifest = null;
  S.rep = {
    appid: 0, name: term, wikiPage: term, sourcesOnly: true,
    sources: [], info: [],
    verdict: {
      kind: 'none', confidence: '', final: true,
      title: 'Download sources',
      explain: `PCGamingWiki has no page for “${term}”, so there is no DRM verdict here. These are the download sites for that name.`,
      active: [], removed: [], possible: [], anticheat: [], notes: []
    }
  };
  document.body.classList.add('open');
  $('#detail').scrollTop = 0;
  draw(S.rep);
  await checkSources(0, term);
}
function welcomeWiki() {
  if (S.view !== 'nonsteam' || S.curWiki) return;
  $('#detail').replaceChildren(h('div', { class: 'wrap welcome' },
    h('h1', {}, 'Check a game that is not on Steam'),
    h('p', {}, 'Type a game name in the search box, press Search, then pick the match from PCGamingWiki.'),
    h('p', { class: 'muted', style: 'margin-top:12px' }, 'If PCGamingWiki has nothing, you can still look up download sources for that name.')));
}

/* ---- right side ---- */
const stub = (id, name = '', wikiPage = '') => ({ appid: id, name, wikiPage, sources: [], verdict: { kind: 'incomplete', title: 'Checking', explain: '', active: [], removed: [], possible: [], anticheat: [], notes: [], confidence: '', final: false } });
const stubWiki = title => stub(0, title, title);

function select(id, name) {
  if (S.cur !== id) { S.sources = null; S.sourcesBusy = false; S.manifest = null; }
  S.curWiki = '';
  S.sav = null; S.cur = id; S.rep = stub(id, name);
  document.querySelectorAll('.item').forEach(e => e.setAttribute('aria-current', +e.dataset.id === id));
  document.body.classList.add('open');
  $('#detail').scrollTop = 0;
  if (name?.startsWith('Open app ID')) { name = ''; S.rep.name = ''; }
  draw(S.rep);
  api.Lookup(id, false);
}
let frame;
/* Keeps the label in the list in step with what the check found. */
function relabel(r) {
  const has = l => l.some(f => f.tech.id === 'denuvo'), st = has(r.verdict.active) ? 'present' : has(r.verdict.removed) ? 'removed' : '';
  const m = $(`.item[data-id="${r.appid}"] .mark`), i = S.denuvo?.items.find(i => i.appid === r.appid);
  if (!st) return;
  if (i) i.state = st;
  if (S.view === 'installed') return;
  const n = h('span', { class: 'mark ' + LABEL[st][1] }, LABEL[st][0]);
  if (m && m.textContent !== 'Aderow') m.replaceWith(n); else if (!m) $(`.item[data-id="${r.appid}"] small`)?.prepend(n);
}
on('report', r => {
  if (r.wikiPage) {
    if (r.wikiPage !== S.curWiki) return;
  } else {
    if (r.appid !== S.cur || S.curWiki) return;
    if (r.verdict.final) relabel(r);
  }
  S.rep = r; cancelAnimationFrame(frame); frame = requestAnimationFrame(() => draw(r));
});
const back = () => {
  document.body.classList.remove('open');
  if (S.curWiki) { $('#list .item[aria-current="true"]')?.focus(); return; }
  $(`.item[data-id="${S.cur || S.sav}"]`)?.focus();
};

function mark(s) {
  if (s.status !== 'ok') return s.status;
  const e = s.evidence, core = x => ['antitamper', 'online', 'legacy', 'launcher', 'other'].includes(x.tech.cat);
  return e.some(x => x.state === 'present' && core(x)) ? 'hit' : e.some(x => x.state === 'removed') ? 'gone' : e.length ? 'info' : 'clear';
}
const MARKTEXT = { hit: 'DRM reported', gone: 'Removal reported', info: 'Other finding', clear: 'Nothing found', error: 'Not reachable', pending: 'Checking', skipped: 'Skipped' };

function finds(title, l) {
  return l.length ? [h('h3', {}, title), h('div', { class: 'finds' }, l.map(f => h('div', {}, h('b', {}, f.tech.name), h('p', {}, f.why))))] : [];
}
const NOTE = { removed: ['Removed', 'k-removed'], active: ['In use', 'k-antitamper'], info: ['Note', 'k-none'] };
function notices(r) {
  const order = { removed: 0, active: 1, info: 2 };
  const l = r.sources.flatMap(s => (s.notices || []).map(n => ({ ...n, src: s.name }))).sort((a, b) => order[a.kind] - order[b.kind]);
  return l.length ? [h('h3', {}, 'Important notices'), h('div', { class: 'notices' }, l.map(n => h('div', {}, h('span', { class: 'mark ' + NOTE[n.kind][1] }, NOTE[n.kind][0]),
    h('p', {}, n.text), n.url ? h('button', { class: 'link', onclick: () => openURL(n.url) }, n.src) : h('span', {}, n.src))))] : [];
}
const watched = id => S.watch.items.some(i => i.appid === id);
async function toggleWatch(r) {
  const on = !watched(r.appid), has = l => l.some(f => f.tech.id === 'denuvo'), v = r.verdict;
  S.watch = await api.WatchSet(r.appid, r.name, has(v.active) ? 'present' : has(v.removed) ? 'removed' : 'none', on);
  toast(on ? 'You will be told when this game gains or loses Denuvo' : 'No longer watching this game');
  if (S.cur === r.appid) draw(r);
  if (S.view === 'denuvo' && S.dfilter === 'watched') drawDenuvo();
}
on('watch', v => { S.watch = v; if (S.view === 'denuvo' && S.dfilter === 'watched') drawDenuvo(); if (!S.cur && S.sav == null) welcome(); });

/* ---- manifest and download tools inside the game page ---- */
function toolsSection(r) {
  const m = S.manifest && S.manifest.appid === r.appid ? S.manifest : null;
  const busy = !!m?.busy;
  const isApplied = (S.applied?.items || []).some(x => x.appid === r.appid);
  if (S.applied === null && !S.appliedBusy) loadApplied();
  return [
    h('h3', {}, 'Manifest and tools'),
    h('div', { class: 'acts' },
      h('button', { 'data-f': 'manifest', disabled: busy, onclick: () => applyManifest(r.appid) }, busy ? 'Applying manifest…' : 'Apply Hubcap manifest'),
      isApplied && h('button', { 'data-f': 'unmanifest', onclick: () => removeManifest(r.appid) }, 'Remove manifest'),
      r.installed && h('button', { 'data-f': 'ostd', onclick: () => deployBypass(r.appid) }, 'Deploy OST bypass'),
      r.installed && h('button', { 'data-f': 'ostr', onclick: () => ostRemove(r.appid) }, 'Remove OST bypass')),
    m && m.msg && h('p', { class: 'tool-msg' + (m.ok ? '' : ' bad') }, m.msg,
      !m.ok && m.keyUrl ? [' ', h('button', { class: 'link', onclick: () => openURL(m.keyUrl) }, 'Manage your Hubcap keys')] : null)
  ];
}
async function loadApplied() {
  S.appliedBusy = 1;
  try { S.applied = await api.AppliedView(); }
  catch { S.applied = { items: [] }; }
  S.appliedBusy = 0;
  if (S.view === 'tools') paintApplied();
  else if (S.cur && S.rep) draw(S.rep);
}
async function removeManifest(id) {
  if (!confirm('Remove the manifest and Lua files for this game?\n\nOST bypass files, if any, stay where they are.')) return;
  try {
    const r = await api.RemoveManifest(id);
    toast(r.message || (r.ok ? 'Manifest removed' : 'Could not remove the manifest'));
    if (!r.ok && r.message) S.toolsMsg = r.message;
  } catch (e) { toast(errText(e)); }
  S.applied = null;
  if (S.view === 'tools') { drawToolsView(); } else if (S.cur && S.rep) draw(S.rep);
}
async function applyManifest(id) {
  if (S.manifest?.busy) return;
  S.manifest = { appid: id, busy: true, ok: true, msg: '', keyUrl: '' };
  if (S.cur === id) draw(S.rep || stub(id));
  let r;
  try {
    r = await api.ApplyManifest(id, '', false);
  } catch (e) {
    S.manifest = { appid: id, busy: false, ok: false, msg: errText(e), keyUrl: '' };
    if (S.cur === id) draw(S.rep || stub(id));
    toast(errText(e));
    return;
  }
  if (!r.ok) {
    S.manifest = { appid: id, busy: false, ok: false, msg: r.message || 'The manifest could not be applied.', keyUrl: r.keyUrl || '' };
    if (S.cur === id) draw(S.rep || stub(id));
    toast(r.status === 'rejected' ? 'Hubcap rejected the API key' : 'Manifest not applied');
    return;
  }
  S.manifest = { appid: id, busy: false, ok: true,
    msg: `Applied ${r.result.manifests} manifest(s) and ${r.result.luas} Lua file(s) with ${r.result.tool}.` + (r.message ? ' ' + r.message : ''),
    keyUrl: r.keyUrl || '' };
  S.applied = null;
  if (S.cur === id) draw(S.rep || stub(id));
  toast('Manifest applied');
  if (confirm('Restart Steam now to load the manifest?')) {
    try { await api.RestartSteam(); toast('Steam restarted'); } catch (e) { toast(errText(e)); }
  }
}
async function ostRemove(id) {
  try { const msg = await api.OSTRemove(id); toast(msg || 'Done'); S.applied = null; if (S.view === 'tools') drawToolsView(); }
  catch (e) { toast(errText(e)); }
}
async function deployBypass(id) {
  let list;
  try { list = await api.OSTExeCandidates(id); }
  catch (e) { toast(errText(e)); return; }
  if (!list || !list.length) { toast('No .exe was found in the game folder'); return; }
  if (list.length === 1) { await doDeploy(id, list[0].path); return; }
  const box = $('#exelist');
  box.replaceChildren(...list.map(c => h('button', { class: 'exe-row', onclick: () => { $('#exedlg').close(); doDeploy(id, c.path); } },
    h('small', { class: 'muted' }, c.dir),
    h('b', {}, c.name),
    h('small', { class: 'muted' }, c.path))));
  $('#exedlg').showModal();
}
async function doDeploy(id, exe) {
  try { toast((await api.OSTDeployExe(id, exe)) || 'Done'); }
  catch (e) { toast(errText(e)); }
  S.applied = null;
  if (S.view === 'tools') drawToolsView();
  else if (S.cur && S.rep) draw(S.rep);
}
const sourceKey = (r) => r.appid > 0 ? `a:${r.appid}` : `w:${r.wikiPage || r.name}`;
const currentSourceKey = () => S.cur > 0 ? `a:${S.cur}` : (S.curWiki ? `w:${S.curWiki}` : '');
function downloadsSection(r) {
  const key = sourceKey(r);
  const cur = S.sources && S.sources.key === key;
  const items = cur ? S.sources.items : null;
  return [
    h('h3', {}, 'Download sources'),
    !cur && h('button', { 'data-f': 'src', disabled: S.sourcesBusy, onclick: () => checkSources(r.appid, r.name) }, S.sourcesBusy ? 'Checking…' : 'Check sources'),
    cur && S.sourcesBusy && h('p', { class: 'muted' }, 'Checking download sites…'),
    items && items.length === 0 && !S.sourcesBusy && h('p', { class: 'muted' }, 'No sites are configured. Check sites.json.'),
    items && items.length > 0 && h('div', { class: 'source-list' }, items.map(x => {
      const grey = x.status !== 'found';
      const open = x.url || (x.links && x.links[0]) || '';
      return h('div', { class: 'source-row' },
        h('span', { class: 'mark ' + sourceClass(x.status) }, sourceLabel(x.status)),
        h('button', { class: 'link' + (grey ? ' muted' : ''), onclick: () => { if (open) openURL(open); } }, x.name),
        h('small', { class: 'muted' }, x.error || '')
      );
    }))
  ];
}
const sourceClass = s => ({ found: 'k-drmfree', notfound: 'k-none', unknown: 'k-launcher', error: 'k-antitamper' }[s] || 'k-none');
const sourceLabel = s => ({ found: 'Found', notfound: 'Not found', unknown: "Couldn't check", error: 'Error' }[s] || s);
async function checkSources(id, name) {
  if (S.sourcesBusy) return;
  const key = id > 0 ? `a:${id}` : `w:${name}`;
  S.sourcesBusy = true;
  S.sources = { key, items: null };
  if (currentSourceKey() === key) draw(S.rep || stub(id, name));
  let items;
  try { items = await api.DownloadSources(id, name); }
  catch (e) { toast(errText(e)); items = []; }
  S.sourcesBusy = false;
  if (currentSourceKey() === key) { S.sources = { key, items }; draw(S.rep || stub(id, name)); }
}

function draw(r) {
  const v = r.verdict, d = $('#detail'), y = d.scrollTop, n = { high: 3, medium: 2, low: 1 }[v.confidence] || 0, top = v.active[0];
  const waiting = !v.final, isWiki = !!r.wikiPage, isSourcesOnly = !!r.sourcesOnly;
  const facts = [r.developer, r.released && (r.soon ? `coming ${r.released}` : `released ${r.released}`), r.updated && `last update ${fmtDate(r.updated)}`, r.installed && 'installed on this PC', r.playtime > 0 && `${(r.playtime / 60).toFixed(1)} hours played`, r.appid > 0 && `app ID ${r.appid}`, isWiki && !isSourcesOnly && 'checked on PCGamingWiki'].filter(Boolean);
  const pic = r.header ? img(r.header) : h('div', { class: 'ph' });
  const old = d.querySelector('.game > img');
  const refocus = document.activeElement?.closest?.('#detail') && document.activeElement.dataset.f;
  d.replaceChildren(h('div', { class: 'wrap' },
    h('button', { id: 'back', onclick: back }, 'Back to list'),
    h('header', { class: 'game' }, old && r.header && old.getAttribute('src') === r.header ? old : pic, h('div', {},
      h('h1', {}, r.name || `App ${r.appid}`),
      h('p', { class: 'facts' }, facts.map(f => h('span', {}, f))),
      h('div', { class: 'acts' },
        h('button', { 'data-f': 'again', disabled: waiting, onclick: () => isSourcesOnly ? findSourcesForTerm(r.name) : isWiki ? api.LookupWiki(r.wikiPage) : api.Lookup(r.appid, true) }, waiting ? 'Checking…' : 'Check again'),
        h('button', { 'data-f': 'copy', disabled: waiting, onclick: () => copy(report(r)).then(() => toast('Report copied')) }, 'Copy report'),
        !isWiki && h('button', { 'data-f': 'store', onclick: () => openURL(`https://store.steampowered.com/app/${r.appid}/`) }, 'Open store page'),
        h('button', { 'data-f': 'wiki', onclick: () => openURL(isSourcesOnly
          ? `https://www.pcgamingwiki.com/w/index.php?search=${encodeURIComponent(r.wikiPage)}`
          : r.sources.find(s => s.id === 'wiki')?.url || (isWiki ? `https://www.pcgamingwiki.com/wiki/${encodeURIComponent(r.wikiPage.replace(/ /g, '_'))}` : `https://www.pcgamingwiki.com/api/appid.php?appid=${r.appid}`)) }, 'PCGamingWiki'),
        !isWiki && h('button', { 'data-f': 'watch', disabled: waiting, 'aria-pressed': String(watched(r.appid)), title: 'Get a notification when this game gains or loses Denuvo', onclick: () => toggleWatch(r) }, watched(r.appid) ? 'Watching for Denuvo' : 'Watch for Denuvo'),
        r.installed && h('button', { 'data-f': 'sync', onclick: () => openSave(r.appid) }, 'Back up saves')))),
    h('section', { class: 'band k-' + v.kind, 'aria-live': 'polite' },
      h('h2', {}, v.title + (waiting && v.title === 'Checking' ? '…' : '')),
      n > 0 && !(waiting && v.kind === 'incomplete') && h('div', { class: 'sure' }, h('i', { 'aria-hidden': 'true' }, [1, 2, 3].map(i => h('span', { class: i <= n ? 'on' : '' }))), waiting ? 'Still checking' : { high: 'High certainty', medium: 'Medium certainty', low: 'Low certainty' }[v.confidence]),
      v.explain && h('p', {}, v.explain), top && top.why && h('p', { class: 'why' }, top.why)),
    v.notes.length > 0 && h('div', { class: 'notes' }, v.notes.map(t => h('p', {}, t))),
    notices(r),
    finds('Also in this game', v.active.slice(1)),
    finds('Removed', v.removed),
    finds(v.kernel ? 'Anti-cheat, runs at kernel level' : 'Anti-cheat', v.anticheat),
    finds('Possible, not confirmed', v.possible),
    r.short && [h('h3', {}, 'About the game'), h('p', { class: 'muted' }, r.short)],
    r.info?.length > 0 && h('dl', { class: 'info' }, r.info.map(([k, t]) => h('div', {}, h('dt', {}, k), h('dd', {}, t)))),
    r.sources.length > 0 && [h('h3', {}, 'What each source says'), h('table', {}, h('tbody', {}, r.sources.map(s => h('tr', { class: s.status === 'pending' ? 'pending' : '' },
      h('td', {}, h('span', { class: 'st ' + mark(s), title: MARKTEXT[mark(s)], role: 'img', 'aria-label': MARKTEXT[mark(s)] }), s.url && s.status === 'ok' ? h('button', { class: 'link', 'data-f': s.id, onclick: () => openURL(s.url) }, s.name) : s.name),
      h('td', {}, s.status === 'pending' ? 'Checking…' : s.summary),
      h('td', {}, s.stale ? 'saved copy, ' : '', s.fetched ? ago(s.fetched) : '')))))],
    !isWiki && toolsSection(r),
    downloadsSection(r)));
  d.scrollTop = y;
  if (refocus) d.querySelector(`[data-f="${refocus}"]`)?.focus();
}
function report(r) {
  const v = r.verdict, L = (t, l) => l.length ? [`${t}: ${l.map(f => f.tech.name).join(', ')}`] : [];
  const head = r.sourcesOnly ? `${r.name} (download sources)` : r.wikiPage ? `${r.name} (PCGamingWiki)` : `${r.name} (app ${r.appid})`;
  const conf = v.confidence ? `, ${v.confidence} certainty` : '';
  return [head, `${v.title}${conf}`, ...L('DRM', v.active), ...L('Removed', v.removed), ...L('Anti-cheat', v.anticheat), ...L('Possible', v.possible), ...r.sources.flatMap(s => (s.notices || []).map(n => `Notice (${s.name}): ${n.text}`)), '',
    ...r.sources.filter(s => s.status !== 'skipped').map(s => `${s.name}: ${s.summary}`), '', `Checked ${new Date().toLocaleString('en-GB')} with SteamLookup`].join('\n');
}
async function welcome() {
  if (S.cur || S.sav != null || S.view === 'tools' || S.view === 'nonsteam') return;
  const l = S.denuvo ||= await api.DenuvoList();
  if (S.cur || S.sav != null || S.view === 'tools' || S.view === 'nonsteam') return;
  const top = [...l.items].sort((a, b) => b.date.localeCompare(a.date)).slice(0, 12);
  const line = (i, label, cls, date) => h('button', { class: 'chg', onclick: () => select(i.appid, i.name) }, h('span', { class: 'mark ' + cls }, label), h('b', {}, i.name), h('span', { class: 'muted' }, fmtDate(date)));
  $('#detail').replaceChildren(h('div', { class: 'wrap welcome' }, h('h1', {}, 'Pick a game to see its DRM'),
    h('p', {}, 'Every check compares Steam, PCGamingWiki, licence agreements, developer announcements and, for installed games, the files on your PC.'),
    h('h3', {}, 'Your Denuvo alerts'),
    S.watch.changes.length ? S.watch.changes.slice(0, 5).map(c => line(c, c.state === 'removed' ? 'Removed' : c.back ? 'Added back' : 'Added', c.state === 'removed' ? 'k-removed' : 'k-antitamper', c.at))
      : h('p', { class: 'muted', style: 'margin-bottom:6px' }, 'You get a notification when a game you follow gains or loses Denuvo. Nothing has changed so far.'),
    sw(S.watch.library, 'Follow my installed games', 'Alerts arrive while SteamLookup is running. To get them with the window closed, turn on “Keep running” in the Saves tab.', async x => { S.watch = await api.WatchLibrary(x); welcome(); }),
    h('h3', {}, 'Latest entries on the Denuvo list'), top.map(i => h('button', { class: 'chg', onclick: () => select(i.appid, i.name) },
      h('span', { class: 'mark ' + LABEL[i.state][1] }, i.state === 'present' ? 'Uses Denuvo' : 'Removed'), h('b', {}, i.name), h('span', { class: 'muted' }, fmtDate(i.date))))));
}

/* ---- saves ---- */
const SAVE = {
  synced: ['Backed up', 'k-drmfree', 'The saves on this PC and on Google Drive are the same.'],
  local: ['Not backed up yet', 'k-launcher', 'This PC has newer saves than Google Drive.'],
  nocloud: ['Not backed up yet', 'k-launcher', 'There is no backup on Google Drive yet.'],
  cloud: ['Newer backup available', 'k-online', 'Google Drive has newer saves than this PC, or this PC has none.'],
  conflict: ['Choose which saves to keep', 'k-antitamper', 'The saves on this PC and on Google Drive are different, and it is not clear which are right. Nothing is changed until you choose. The other version stays in the history.'],
  nosaves: ['No saves found', 'k-none', 'Start the game once, or choose the save folder by hand.'],
  playing: ['Game is running', 'k-steam', ''],
  working: ['Working…', 'k-none', ''], checking: ['Checking…', 'k-none', ''], unknown: ['Not checked yet', 'k-none', ''],
  signedout: ['Not signed in', 'k-none', 'Sign in to Google to back up this game.'],
  error: ['Something went wrong', 'k-antitamper', ''],
};
const bytes = n => n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(0)} KB` : `${(n / 1048576).toFixed(1)} MB`;
const when = s => { const d = new Date(s); return !s || isNaN(d) ? 'none' : d.toLocaleString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' }); };

async function drawSaves() {
  S.saves ||= await api.SavesView();
  if (S.adding && !S.lib) S.lib = await api.Installed();
  if (S.view !== 'saves') return;
  const box = $('#list'), y = box.scrollTop, f = document.activeElement?.closest?.('#list .item')?.dataset.id;
  if (S.adding) {
    const have = new Set(S.saves.games.map(g => g.appid)), l = S.lib.games.filter(g => !have.has(g.appid) && match(g.name));
    status(l.length ? 'Choose an installed game' : 'No other installed games found');
    box.replaceChildren(...l.map(g => row(g.appid, g.name, '', null, S.imgs[g.appid]?.s || imgFor(g.appid), () => openSave(g.appid))));
    if (S.lib.games.some(g => !S.imgs[g.appid])) api.Images(S.lib.games.map(g => g.appid)).then(m => { const n = Object.keys(S.imgs).length; Object.assign(S.imgs, m); if (Object.keys(S.imgs).length > n) drawSaves(); }).catch(() => {});
    return;
  }
  const l = S.saves.games.filter(g => match(g.name));
  status(S.saves.games.length ? `${S.saves.games.length} ${S.saves.games.length === 1 ? 'game' : 'games'}` : 'No games added yet');
  box.replaceChildren(...l.map(g => {
    const [t, k] = SAVE[g.status.state] || SAVE.unknown, r = row(g.appid, g.name, t, null, S.imgs[g.appid]?.s || imgFor(g.appid), () => showSave(g.appid));
    r.querySelector('small').prepend(h('span', { class: 'mark ' + k, style: 'width:10px;height:10px;padding:0;line-height:1' }));
    r.setAttribute('aria-current', String(g.appid === S.sav));
    return r;
  }));
  box.scrollTop = y; if (f) box.querySelector(`[data-id="${f}"]`)?.focus();
  const miss = S.saves.games.map(g => g.appid).filter(i => !(i in S.imgs));
  if (miss.length) { miss.forEach(i => { S.imgs[i] = {}; }); api.Images(miss).then(m => { Object.assign(S.imgs, m); drawSaves(); }).catch(() => {}); }
}
async function openSave(id) {
  S.saves = await api.SavesView();
  if (!S.saves.games.some(g => g.appid === id)) { await api.SaveAdd(id); S.saves = await api.SavesView(); }
  if (S.view !== 'saves') leave();
  S.adding = false; $('#q').value = S.term = '';
  setView('saves'); showSave(id);
}
async function showSave(id) {
  S.cur = 0; S.sav = id; S.hist = null;
  if (!S.saves) { S.saves = await api.SavesView(); drawTools(); }
  if (S.sav !== id) return;
  if (id) document.body.classList.add('open');
  $('#detail').scrollTop = 0; drawSaves(); drawSave();
}
const sw = (on, label, hint, fn, off) => h('label', { class: 'switch' }, h('input', { type: 'checkbox', checked: on, disabled: off, onchange: e => fn(e.target.checked) }), h('span', {}, h('b', {}, label), hint && h('small', {}, hint)));
async function signIn(b) {
  b.disabled = true; b.textContent = 'Waiting for your browser…';
  try { await api.SaveSignIn(); toast('Signed in to Google Drive'); } catch (e) { toast(errText(e)); }
  S.saves = await api.SavesView(); drawTools(); drawSaves(); drawSave();
}
const signButton = () => h('button', { class: 'primary', onclick: e => signIn(e.currentTarget) }, 'Sign in to Google');

async function saveHome() {
  const v = S.saves, set = await api.GetSettings(), put = async x => { try { await api.SaveSettings({ ...await api.GetSettings(), ...x }); } catch (e) { toast(errText(e)); } saveHome(); };
  if (S.sav !== 0) return;
  $('#detail').replaceChildren(h('div', { class: 'wrap welcome' },
    h('h1', {}, 'Save Sync'),
    h('p', {}, 'Keeps your game saves on your own Google Drive and moves them between your PCs. SteamLookup only sees the files it put there itself.'),
    v.oldHooks > 0 && h('div', { class: 'callout' }, h('p', {}, `The previous Save Sync left a version.dll in ${v.oldHooks} game ${v.oldHooks === 1 ? 'folder' : 'folders'}. It is no longer needed, and it still starts the old program when you play.`),
      h('button', { class: 'primary', onclick: async () => { const r = await api.SaveCleanup(); toast(r.failed?.length ? `Removed ${r.removed}. Close the games using the other ${r.failed.length} and try again` : `Removed ${r.removed} old ${r.removed === 1 ? 'file' : 'files'}`); } }, 'Remove the old files')),
    h('h3', {}, 'Google Drive'),
    v.signedIn ? h('div', { class: 'row' }, h('span', { style: 'flex:1' }, v.account ? `Signed in as ${v.account}` : 'Signed in'), h('button', { onclick: async () => { if (confirm('Sign out of Google Drive?\n\nYour backups stay there. New saves are not backed up until you sign in again.')) { await api.SaveSignOut(); } } }, 'Sign out'))
      : h('div', {}, h('p', { class: 'muted', style: 'margin-bottom:10px' }, 'Google may say the app is not verified. If so, choose Advanced, then Go to SteamLookup, and leave the Drive permission ticked.'), signButton()),
    h('h3', {}, 'After playing'),
    sw(set.background, 'Keep running when I close the window', 'Then saves are backed up as soon as you stop playing. Otherwise that happens the next time you start SteamLookup.', x => put({ background: x, startup: x && set.startup })),
    sw(set.backgroundNotification !== false, 'Show a notification when running in the background', 'Let me know when the window is hidden and SteamLookup keeps running.', x => put({ backgroundNotification: x })),
    sw(
    set.ostBypassNotifications !== false,
    'OST bypass notifications',
    'Show notifications when the OST bypass handles an installed game.',
    x => put({ ostBypassNotifications: x })),
    sw(set.startup, 'Start with Windows, without a window', null, x => put({ startup: x }), !set.background),
    h('h3', {}, 'Games'),
    h('p', { class: 'muted' }, v.games.length ? 'Choose a game on the left to see its backups.' : 'Use “Add a game” on the left to pick an installed game.')));
}

function drawSave() {
  if (S.sav == null || !S.saves) return;
  if (S.sav === 0) return saveHome();
  const g = S.saves.games.find(g => g.appid === S.sav);
  if (!g) { S.sav = 0; document.body.classList.remove('open'); return saveHome(); }
  const s = g.status, [title, k, text] = SAVE[s.state] || SAVE.unknown, d = $('#detail'), y = d.scrollTop;
  const busy = ['working', 'checking', 'playing', 'signedout'].includes(s.state), cloud = !!s.cloudTime, here = !!s.localTime;
  const focus = document.activeElement?.closest?.('#detail') && document.activeElement.dataset.f;
  const up = () => { if (!cloud || s.state === 'local' || confirm('Replace the backup on Google Drive with the saves on this PC?\n\nThe present backup is kept in the history.')) api.SaveSync(g.appid, 'upload'); };
  const down = () => { if (!here || confirm('Replace the saves on this PC with the backup from Google Drive?\n\nThe present saves are kept in the history.')) api.SaveSync(g.appid, 'download'); };
  const old = d.querySelector('.game > img'), src = `https://shared.fastly.steamstatic.com/store_item_assets/steam/apps/${g.appid}/header.jpg`;
  const pick = async () => { const p = native ? await api.PickFolder(`Choose the save folder of ${g.name}`) : prompt('Folder'); if (p) try { await api.SaveFolder(g.appid, p); } catch (e) { toast(errText(e)); } };
  d.replaceChildren(h('div', { class: 'wrap' },
    h('button', { id: 'back', onclick: back }, 'Back to list'),
    h('header', { class: 'game' }, old && old.dataset.id === String(g.appid) ? old : img(S.imgs[g.appid]?.l || src), h('div', {},
      h('h1', {}, g.name || `App ${g.appid}`),
      h('p', { class: 'facts' }, new Date(g.lastSync).getFullYear() > 2000 ? `Last ${g.last === 'downloaded' ? 'restored' : 'backed up'} ${when(g.lastSync)}` : 'Never synced'),
      h('div', { class: 'acts' }, h('button', { 'data-f': 'home', onclick: () => showSave(0) }, 'Save Sync settings'), h('button', { 'data-f': 'drm', onclick: () => select(g.appid, g.name) }, 'Show DRM')))),
    h('section', { class: 'band ' + k, 'aria-live': 'polite' }, h('h2', {}, title), h('p', {}, s.message || text)),
    s.state === 'signedout' ? h('div', { class: 'acts' }, signButton()) : [h('div', { class: 'sides' },
      h('div', {}, h('h3', {}, 'On this PC'), h('p', {}, when(s.localTime)), h('p', { class: 'muted' }, here ? bytes(s.localSize) : 'No saves found'),
        h('button', { 'data-f': 'up', class: ['local', 'nocloud'].includes(s.state) ? 'primary' : '', disabled: busy || !here || s.state === 'synced', onclick: up }, s.state === 'conflict' ? 'Keep these' : 'Back up now')),
      h('div', {}, h('h3', {}, 'On Google Drive'), h('p', {}, when(s.cloudTime)), h('p', { class: 'muted' }, cloud ? [bytes(s.cloudSize), s.cloudFrom && `from ${s.cloudFrom}`].filter(Boolean).join(', ') : 'No backup'),
        h('button', { 'data-f': 'down', class: s.state === 'cloud' ? 'primary' : '', disabled: busy || !cloud || s.state === 'synced', onclick: down }, s.state === 'conflict' ? 'Keep these' : 'Restore to this PC')))],
    h('h3', {}, 'Automatic'),
    sw(g.auto, 'Back up after I play', null, x => api.SaveAuto(g.appid, x, g.autoDownload)),
    sw(g.autoDownload, 'Fetch newer saves from my other PCs', 'Only when nothing has changed on this PC.', x => api.SaveAuto(g.appid, g.auto, x)),
    h('h3', {}, 'Save folder'),
    (g.paths || []).map(p => h('p', { class: 'path' }, p.path || p.template)),
    h('div', { class: 'acts' }, h('button', { 'data-f': 'pick', disabled: busy && s.state !== 'signedout', onclick: pick }, 'Choose folder…'),
      (g.manual || !g.paths?.length) && h('button', { 'data-f': 'find', onclick: () => api.SaveFolder(g.appid, '').catch(e => toast(errText(e))) }, 'Look it up again')),
    h('h3', {}, 'History'),
    history(g, busy),
    h('div', { class: 'acts', style: 'margin-top:34px' }, h('button', { 'data-f': 'check', disabled: busy, onclick: () => api.SaveCheck(g.appid) }, 'Check again'),
      h('button', { 'data-f': 'rm', onclick: () => { if (confirm(`Stop backing up ${g.name}?\n\nNothing is deleted, here or on Google Drive.`)) api.SaveRemove(g.appid); } }, 'Stop backing up'))));
  const i = d.querySelector('.game > img'); if (i) i.dataset.id = g.appid;
  d.scrollTop = y;
  if (focus) d.querySelector(`[data-f="${focus}"]`)?.focus();
}
function history(g, busy) {
  if (g.status.state === 'signedout') return h('p', { class: 'muted' }, 'Sign in to see earlier versions.');
  if (!S.hist) return h('button', { 'data-f': 'hist', onclick: async e => {
    e.currentTarget.disabled = true; const id = g.appid;
    try { const l = await api.SaveHistory(id); if (S.sav === id) { S.hist = l || []; drawSave(); } } catch (x) { toast(errText(x)); drawSave(); }
  } }, 'Show earlier versions');
  if (!S.hist.length) return h('p', { class: 'muted' }, 'No earlier versions yet. One is kept each time a backup is replaced.');
  return h('div', { class: 'finds' }, S.hist.map(v => h('div', { class: 'ver' }, h('b', {}, when(v.time)), h('p', {}, bytes(v.size) + (v.local ? ', replaced by a restore' : '')),
    h('button', { disabled: busy, onclick: () => { if (confirm(`Bring back the saves from ${when(v.time)}?\n\nThe present saves are kept in the history.`)) { S.hist = null; api.SaveRestore(g.appid, v.id); } } }, 'Restore'))));
}
on('saves', v => {
  const b = S.saves?.signedIn; S.saves = v;
  if (S.view === 'saves') { if (b !== v.signedIn) drawTools(); if (!S.adding) drawSaves(); }
  if (S.sav != null) drawSave();
});

/* ---- tools page ---- */
async function drawToolsView() {
  if (S.view !== 'tools') return;
  S.cur = 0; S.curWiki = ''; S.sav = null;
  status('Tools');
  $('#list').replaceChildren();
  document.body.classList.add('open');
  try { S.settings = await api.GetSettings(); } catch { S.settings = S.settings || {}; }
  if (S.ostAssets === undefined) S.ostAssets = await api.OSTAssetsStatus().catch(() => ({}));
  if (S.ostState === null) S.ostState = await api.OSTStatus().catch(() => ({}));
  if (S.view !== 'tools') return;
  renderTools();
  if (!S.hstats && !S.hstatsBusy) loadHubcapStats();
  if (S.applied === null && !S.appliedBusy) loadApplied();
}
async function loadHubcapStats() {
  S.hstatsBusy = true;
  try { S.hstats = await api.HubcapStats(); }
  catch (e) { S.hstats = { status: 'unreachable', message: errText(e), keyUrl: KEYPAGE }; }
  S.hstatsBusy = false;
  if (S.view === 'tools') renderTools();
}
function hstatsBlock() {
  const hs = S.hstats;
  if (!hs) return h('p', { class: 'hstat muted' }, 'Checking your Hubcap key…');
  switch (hs.status) {
    case 'ok': {
      const s = hs.stats || {};
      const pct = s.daily_limit > 0 ? Math.min(100, Math.round(100 * s.daily_usage / s.daily_limit)) : 0;
      return h('div', { class: 'hstat' },
        h('p', {}, h('b', {}, s.username ? `Signed in as ${s.username}` : 'API key accepted')),
        h('p', { class: 'muted' }, s.daily_limit > 0 ? `${s.daily_usage} of ${s.daily_limit} requests used today` : `${s.daily_usage || 0} requests used today`),
        s.daily_limit > 0 && h('div', { class: 'bar', role: 'img', 'aria-label': `${pct}% of today's limit used` }, h('span', { style: `width:${pct}%` })),
        s.api_key_expires_at && h('p', { class: 'muted' }, `Key expires ${fmtDate(s.api_key_expires_at)}`),
        s.can_make_requests === false && h('p', { class: 'tool-msg bad' }, 'The daily limit for this key is used up. Try again tomorrow.'));
    }
    case 'nokey':
      return h('p', { class: 'hstat muted' }, 'No Hubcap API key is saved yet. Paste one above, or get a key at ',
        h('button', { class: 'link', onclick: () => openURL(hs.keyUrl || KEYPAGE) }, 'hubcapmanifest.com/api-keys/stats'), '.');
    case 'rejected':
      return h('p', { class: 'tool-msg bad' }, hs.message || 'Hubcap rejected this API key.',
        ' ', h('button', { class: 'link', onclick: () => openURL(hs.keyUrl || KEYPAGE) }, 'Manage your Hubcap keys'));
    default:
      return h('p', { class: 'tool-msg' }, hs.message || 'Could not reach Hubcap.',
        ' ', h('button', { class: 'link', onclick: () => { S.hstats = null; S.hstatsBusy = false; loadHubcapStats(); } }, 'Try again'));
  }
}
function appliedRows() {
  if (S.applied === null) {
    if (!S.appliedBusy) loadApplied();
    return [h('p', { class: 'hstat muted' }, 'Loading applied manifests…')];
  }
  const all = S.applied.items || [];
  if (!all.length) return [h('p', { class: 'hstat muted' }, 'No manifests are applied. They are read from config\\stplug-in and config\\lua in the Steam folder.')];
  const q = (S.appliedFilter || '').trim().toLowerCase();
  const items = q ? all.filter(g =>
    (g.name || '').toLowerCase().includes(q) ||
    String(g.appid).includes(q) ||
    (g.files || []).some(f => f.toLowerCase().includes(q))) : all;
  if (!items.length) return [h('p', { class: 'hstat muted' }, `No applied manifests match “${S.appliedFilter.trim()}”.`)];
  return [h('div', { class: 'applied-list' }, items.map(g => h('div', { class: 'applied-card' },
    h('div', { class: 'applied-main' },
      h('b', { class: 'applied-name' }, g.name || `App ${g.appid}`),
      h('span', { class: 'applied-meta muted' }, `${g.name ? 'App ' + g.appid + ' · ' : ''}${g.tool}${g.hasBypass ? ' · OST bypass' : ''}`),
      g.files?.length ? h('div', { class: 'applied-files' }, g.files.map(f => h('code', {}, f))) : null,
      h('div', { class: 'applied-dir muted' }, g.dir || 'Game folder not found')),
    h('div', { class: 'applied-actions' },
      h('button', { onclick: () => removeManifest(g.appid) }, 'Remove manifest'),
      h('button', { disabled: !g.dir, onclick: () => deployBypass(g.appid) }, 'Deploy bypass'),
      g.hasBypass && h('button', { onclick: () => ostRemove(g.appid) }, 'Remove bypass')))))];
}
function appliedBlock() {
  return h('div', { class: 'applied-wrap' },
    h('input', { id: 'appq', class: 'applied-search', type: 'search', placeholder: 'Search applied manifests by name, app ID or file', value: S.appliedFilter || '', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'Search applied manifests',
      oninput: e => { S.appliedFilter = e.target.value; paintApplied(); } }),
    h('div', { id: 'applied-list' }, appliedRows()));
}
function paintApplied() {
  const box = $('#applied-list');
  if (!box) { if (S.view === 'tools') renderTools(); return; }
  box.replaceChildren(...appliedRows());
}
function renderTools() {
  const s = S.settings || {}, a = S.ostAssets || {}, o = S.ostState || {};
  $('#detail').replaceChildren(h('div', { class: 'wrap tools' },
    h('button', { id: 'back', onclick: back }, 'Back to list'),
    h('h1', {}, 'Tools'),
    S.toolsMsg && h('p', { class: 'callout' }, S.toolsMsg),
    h('h3', {}, 'Hubcap manifests'),
    h('p', { class: 'muted' }, 'Adds a game to SteamTools or OpenSteamTool using your Hubcap API key.'),
    h('div', { class: 'row' },
      h('input', { id: 'tkey', type: 'password', placeholder: s.hubcapKey ? 'API key saved' : 'Hubcap API key (smm_…)', value: s.hubcapKey || '', spellcheck: 'false', autocomplete: 'off' }),
      h('button', { onclick: saveHubcapKey }, 'Save key')),
    hstatsBlock(),
    h('p', { class: 'hint' }, 'Get a key or check your limits at ',
      h('button', { class: 'link', onclick: () => openURL(KEYPAGE) }, 'hubcapmanifest.com/api-keys/stats'), '.'),
    h('div', { class: 'row' },
      h('label', { for: 'ttool' }, 'Apply tool'),
      (() => { const x = pick([['SteamTools', 'SteamTools'], ['OpenSteamTool', 'OpenSteamTool']], s.applyTool || 'SteamTools', 'Tool', v => saveToolSettings({ applyTool: v })); x.id = 'ttool'; return x; })()),
    h('div', { class: 'row' },
      h('input', { id: 'tappid', type: 'number', placeholder: 'App ID', min: '1' }),
      h('button', { disabled: S.toolsApplying, onclick: applyManifestByID }, S.toolsApplying ? 'Applying manifest…' : 'Apply manifest')),
    h('h3', {}, 'Applied manifests'),
    appliedBlock(),
    h('h3', {}, 'OpenSteamTool'),
    h('p', { class: 'muted' }, o.installed
      ? (o.enabled ? 'OpenSteamTool.dll is active. Disable it for a clean start, or before launching a game with the OST bypass.' : 'OpenSteamTool.dll is disabled. Enable it to load OpenSteamTool with Steam.')
      : 'OpenSteamTool.dll was not found in the Steam folder. Install the release below first.'),
    o.installed && o.path && h('p', { class: 'muted path' }, o.path),
    h('div', { class: 'acts' },
      o.installed && h('button', { class: o.enabled ? '' : 'primary', onclick: e => runTool(e.currentTarget, () => api.OSTSetEnabled(!o.enabled)) }, o.enabled ? 'Disable OpenSteamTool' : 'Enable OpenSteamTool'),
      h('button', { onclick: e => runTool(e.currentTarget, () => api.OSTInstall()) }, 'Install OpenSteamTool 1.4.8')),
    h('h3', {}, 'CloudRedirect'),
    h('div', { class: 'acts' },
      h('button', { onclick: e => runTool(e.currentTarget, () => api.CloudRedirectInstall()) }, 'Install CloudRedirect'),
      h('button', { onclick: e => runTool(e.currentTarget, () => api.CloudRedirectRemove()) }, 'Remove CloudRedirect')),
    h('h3', {}, 'OST bypass assets'),
    h('p', { class: 'muted' }, `Proxy: ${a.proxyOk ? 'found' : 'missing'} · Handler: ${a.handlerOk ? 'found' : 'missing'} · Folder: ${a.dir || 'not found'}`),
    h('p', { class: 'hint' }, 'Place dwmapi.dll, steam_handler.exe, cloud_redirect.dll and CloudRedirect.exe in the assets folder next to SteamLookup.exe.')));
}
async function saveHubcapKey() {
  await saveToolSettings({ hubcapKey: ($('#tkey')?.value || '').trim() });
}
async function saveToolSettings(x) {
  try {
    const s = await api.GetSettings();
    await api.SaveSettings({ ...s, ...x });
    S.settings = null; S.hstats = null; S.hstatsBusy = false;
    toast('Saved');
    if (S.view === 'tools') drawToolsView();
  } catch (e) { toast(errText(e)); }
}
async function applyManifestByID() {
  const id = +($('#tappid')?.value || 0);
  if (!id) return toast('Enter an App ID');
  const tool = $('#ttool')?.value || '';
  S.toolsApplying = true; renderTools();
  try {
    const r = await api.ApplyManifest(id, tool, false);
    if (r.ok) {
      S.toolsMsg = `Applied ${r.result.manifests} manifest(s) and ${r.result.luas} Lua file(s) with ${r.result.tool}.` + (r.message ? ' ' + r.message : '');
      S.applied = null;
      toast('Manifest applied');
      if (confirm('Restart Steam now?')) { try { await api.RestartSteam(); toast('Steam restarted'); } catch (e) { toast(errText(e)); } }
    } else {
      S.toolsMsg = (r.message || 'The manifest could not be applied.') + (r.status === 'rejected' ? ' Manage your keys at ' + KEYPAGE : '');
      toast(r.status === 'rejected' ? 'Hubcap rejected the API key' : 'Manifest not applied');
    }
  } catch (e) { S.toolsMsg = errText(e); toast(S.toolsMsg); }
  S.toolsApplying = false;
  if (S.view === 'tools') drawToolsView();
}
async function runTool(btn, fn) {
  btn.disabled = true;
  const old = btn.textContent;
  btn.textContent = 'Working…';
  try { S.toolsMsg = (await fn()) || 'Done'; toast('Done'); }
  catch (e) { S.toolsMsg = errText(e); toast(S.toolsMsg); }
  S.ostAssets = undefined; S.ostState = null;
  btn.disabled = false;
  btn.textContent = old;
  if (S.view === 'tools') drawToolsView();
}

/* ---- settings ---- */
async function openSettings() {
  const s = await api.GetSettings();
  $('#sdir').value = s.steamDir;
  $('#hkey').value = s.hubcapKey || '';
  $('#atool').value = s.applyTool || 'SteamTools';
  $('#serr').textContent = '';
  $('#sfound').textContent = S.lib?.steamDir ? `Using ${S.lib.steamDir}` : '';
  $('#settings').showModal();
}
$('#gear').onclick = openSettings;
$('#scancel').onclick = () => $('#settings').close();
$('#pick').hidden = !native;
$('#pick').onclick = async () => { const p = await api.PickFolder('Choose the Steam folder'); if (p) $('#sdir').value = p; };
$('#getkey').onclick = () => openURL(KEYPAGE);
$('#quit').onclick = () => api.Quit();
$('#quit').hidden = !native;
$('#restart').onclick = async e => {
  const b = e.currentTarget; b.disabled = true; b.textContent = 'Restarting Steam…'; $('#serr').textContent = '';
  try { await api.RestartSteam(); toast('Steam restarted'); } catch (x) { $('#serr').textContent = errText(x) + '.'; }
  b.disabled = false; b.textContent = 'Restart Steam';
};
$('#clear').onclick = async () => { await api.ClearCache(); toast('Downloaded data cleared'); };
$('#sform').onsubmit = async e => {
  e.preventDefault();
  try {
    await api.SaveSettings({
      ...await api.GetSettings(),
      steamDir: $('#sdir').value,
      hubcapKey: ($('#hkey')?.value || '').trim(),
      applyTool: $('#atool')?.value || 'SteamTools',
    });
    $('#settings').close();
    toast('Settings saved');
    S.lib = null; S.scan.clear(); S.hstats = null; S.settings = null;
    if (S.view === 'installed') drawInstalled();
    if (S.view === 'tools') drawToolsView();
  }
  catch (x) { $('#serr').textContent = errText(x) + '.'; }
};

/* ---- input ---- */
let deb;
const runSearch = () => { const t = $('#q').value.trim(); if (t === S.term) return; const f = !t !== !S.term; S.term = t; if (f) drawTools(); refresh(); };
$('#q').oninput = () => { if (S.view === 'nonsteam') return; clearTimeout(deb); deb = setTimeout(runSearch, S.view === 'browse' ? 220 : 40); };
$('#q').onkeydown = e => { if (e.key === 'Enter') { clearTimeout(deb); if (S.view === 'nonsteam') searchNonSteam(); else runSearch(); } if (e.key === 'ArrowDown') { e.preventDefault(); $('.item')?.focus(); }
  if (e.key === 'Escape' && e.target.value) { e.preventDefault(); e.stopPropagation(); e.target.value = ''; clearTimeout(deb); if (S.view !== 'nonsteam') runSearch(); } };
$('#tabs').onclick = e => { const v = e.target.dataset.view; if (v && v !== S.view) switchTo(v); };
$('#tabs').onkeydown = e => {
  const d = { ArrowRight: 1, ArrowLeft: -1 }[e.key]; if (!d) return;
  const l = [...$('#tabs').children], n = l[(l.indexOf(e.target) + d + l.length) % l.length]; n.focus(); n.click();
};
$('#list').onscroll = e => { const l = e.currentTarget; if (S.view === 'browse' && l.scrollTop + l.clientHeight > l.scrollHeight - 900) browse(false); };
$('#list').onkeydown = e => {
  const i = e.target.closest('.item'); if (!i) return;
  if (e.key === 'ArrowDown') { e.preventDefault(); i.nextElementSibling?.focus(); }
  if (e.key === 'ArrowUp') { e.preventDefault(); (i.previousElementSibling || $('#q')).focus(); }
};
addEventListener('keydown', e => {
  if ((e.ctrlKey && (e.key === 'k' || e.key === 'f'))) { e.preventDefault(); document.body.classList.remove('open'); $('#q').focus(); $('#q').select(); }
  if (e.key === 'Escape' && document.body.classList.contains('open') && innerWidth <= 820 && !$('#settings').open && !$('#exedlg').open) back();
  if (e.key === 'F5') { e.preventDefault(); if (S.sav != null) api.SaveCheck(S.sav); else if (S.curWiki) api.LookupWiki(S.curWiki); else if (S.cur) api.Lookup(S.cur, true); }
});
if (native) api.NewerVersion().then(v => { if (v) { $('#ver').after(h('p', { class: 'hint' }, h('button', { type: 'button', class: 'link', onclick: () => openURL('https://github.com/Panos-Jr/SteamLookup/releases') }, `Version ${v} is available`))); toast(`Version ${v} is available, see Settings`); } });
if (native) api.Version().then(v => { $('#ver').textContent = 'SteamLookup ' + v; });
setView('browse'); api.WatchView().then(v => { S.watch = v; }).catch(() => {}).finally(welcome);