// The browser half of the HTTP adapter.
//
// It holds no sync logic: every button is one API call, and every number shown
// comes from the server. That is deliberate — the CLI and this page must never
// be able to disagree about what a mapping's state is, and the only way to
// guarantee that is for neither to compute it.
//
// The page is built around one question — what is different, and what do you
// want done about it — rather than around the CLI's verbs. Comparing is the
// primary action, the comparison is the page, and applying acts on the rows
// you ticked. Everything else is secondary and lives behind a disclosure.
//
// Plain ES modules, no build step. Nothing is bundled, minified, or fetched
// from a CDN, so the page cannot rot independently of the binary it ships in.

const $ = (sel) => document.querySelector(sel);

// el builds DOM rather than assembling HTML strings. Paths, error text and
// server names all come from outside and all end up on screen; building nodes
// means none of them can be parsed as markup.
function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === undefined || v === null || v === false) continue;
    if (k === 'class') n.className = v;
    else if (k === 'text') n.textContent = v;
    else if (k.startsWith('on')) n.addEventListener(k.slice(2), v);
    else if (k === 'dataset') Object.assign(n.dataset, v);
    else n.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    n.append(kid.nodeType ? kid : document.createTextNode(String(kid)));
  }
  return n;
}

// put and add are the only ways nodes reach the document.
//
// replaceChildren and append turn a null argument into the literal text "null",
// and every conditional node in this file is written as `cond ? node : null`.
// Filtering in one place means a condition that happens to be false can never
// print itself onto the page.
const clean = (nodes) => nodes.flat().filter((n) => n !== null && n !== undefined && n !== false);
const put = (parent, ...nodes) => parent.replaceChildren(...clean(nodes));
const add = (parent, ...nodes) => parent.append(...clean(nodes));

/* ---------------------------------------------------------------- transport */

async function call(method, path, body) {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  let data = null;
  if (text) { try { data = JSON.parse(text); } catch { data = { message: text }; } }
  if (!res.ok) throw Object.assign(new Error((data && data.message) || res.statusText), data || {});
  return data;
}
const api = {
  get: (p) => call('GET', p),
  post: (p, b) => call('POST', p, b === undefined ? {} : b),
  put: (p, b) => call('PUT', p, b),
  del: (p) => call('DELETE', p),
};

let toastTimer = null;
function toast(msg, kind = 'bad') {
  const t = $('#toast');
  t.textContent = msg;
  t.style.borderColor = kind === 'bad' ? 'var(--bad)' : 'var(--ok)';
  t.classList.remove('hidden');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.add('hidden'), 6000);
}

// handle turns an API failure into the right interaction. A missing password is
// not an error to report, it is a question to ask, and asking it here means
// every call site gets the behaviour without repeating it.
async function handle(err, retry) {
  if (err.error === 'password_required') {
    const pw = await askPassword(err.connection);
    if (pw === null) return;
    await api.post(`/api/connections/${encodeURIComponent(err.connection)}/password`, { password: pw });
    if (retry) return retry();
    return;
  }
  if (err.error === 'busy' && err.job_id) { attach(err.job_id); return; }
  toast(err.message || String(err));
}

/* ------------------------------------------------------------- formatting */

function bytes(n) {
  if (!n) return '0 B';
  const u = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let i = 0, v = n;
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
  return `${v < 10 && i > 0 ? v.toFixed(1) : Math.round(v)} ${u[i]}`;
}
function ms(n) {
  if (n < 1000) return `${n} ms`;
  const s = n / 1000;
  if (s < 90) return `${s.toFixed(1)} s`;
  return `${Math.floor(s / 60)}m ${Math.round(s % 60)}s`;
}
function plural(n, one, many) { return `${n} ${n === 1 ? one : many}`; }

// ago renders an age in the coarsest unit that still says something useful.
function ago(secs) {
  const mins = Math.round(secs / 60);
  if (mins < 60) return `${plural(mins, 'minute', 'minutes')} ago`;
  const hrs = Math.round(mins / 60);
  if (hrs < 24) return `${plural(hrs, 'hour', 'hours')} ago`;
  return `${plural(Math.round(hrs / 24), 'day', 'days')} ago`;
}

// num groups a count's digits. A comparison can run to five figures, and
// "1,031 selected" is read at a glance where "1031" has to be counted.
const num = (n) => n.toLocaleString();

// tail shortens a long path for a cramped place, keeping the end, which is the
// part that identifies it.
function tail(p, max = 34) {
  if (!p || p.length <= max) return p;
  return '…' + p.slice(-(max - 1));
}

const STATUS = {
  same: ['same', 'same'],
  new_local: ['new here', 'new'],
  new_remote: ['new on the far side', 'new'],
  modified: ['changed on both sides', 'conflict'],
  modified_local: ['changed here', 'mod'],
  modified_remote: ['changed on the far side', 'mod'],
  deleted_local: ['deleted here', 'del'],
  deleted_remote: ['deleted on the far side', 'del'],
  conflict_modified: ['changed on both sides', 'conflict'],
  conflict_delete_modify: ['deleted one side, edited the other', 'conflict'],
  renamed: ['renamed', 'mod'],
  type_conflict: ['file on one side, folder on the other', 'conflict'],
  collision: ['two names that match as one', 'conflict'],
  error: ['could not be read', 'conflict'],
  metadata_only: ['timestamp only', 'same'],
};
function statusTag(s) {
  const [label, cls] = STATUS[s] || [s, 'same'];
  return el('span', { class: `tag ${cls}`, text: label, title: s });
}

// ACTION pairs each action with the glyph that shows its direction at a glance,
// because in a long list the direction is what you scan for.
const ACTION = {
  none: ['', '—'],
  copy_to_remote: ['→', 'copy to remote'],
  copy_to_local: ['←', 'copy to local'],
  delete_local: ['✕', 'delete here'],
  delete_remote: ['✕', 'delete on the far side'],
  rename_local: ['↷', 'rename here'],
  rename_remote: ['↷', 'rename on the far side'],
  conflict: ['', 'needs your decision'],
};
const actionText = (a) => (ACTION[a] ? ACTION[a][1] : a);
function actionLabel(a) {
  const [glyph, label] = ACTION[a] || ['', a];
  return el('span', { class: 'act' },
    glyph ? el('span', { class: 'glyph', text: glyph }) : null, label);
}

/* ------------------------------------------------------------------ state */

let state = { connections: [], mappings: [], jobs: [] };
let selected = null;      // mapping id
let stream = null;        // EventSource
let streamJob = null;     // job id being streamed
let live = null;          // latest progress event
let comparison = null;    // last comparison for the selected mapping
let picked = new Set();   // match keys ticked for the next apply
let outcome = null;       // last finished non-diff job, for its report
let comparedAt = 0;       // when the comparison on screen was produced
let sortBy = 'path';      // comparison column the table is ordered by
let sortAsc = true;
let filterText = '';      // path substring the table is narrowed to
let grouped = true;       // gather rows into folder sections
let collapsed = new Set();// folders whose rows are folded away
let anchorKey = null;     // last row ticked without shift, for range selection
let shown = [];           // the rows the table is showing, in display order
let headTick = null;      // the select-everything-shown box
let filterTimer = null;
const rowNodes = new Map();   // match key -> { tr, tick } for the rendered table
const groupNodes = new Map(); // folder -> { tick, rows } for the section headings
let startingFor = null;   // mapping asked to run, whose job id has not come back
let startingKind = '';    // what that run is, so the page can name it

// busyNow is true from the moment a run is asked for, not from the moment the
// server answers with a job id. On a share that round trip is not instant, and
// a page that leaves its buttons live in between invites a second run that the
// per-mapping lock can only refuse.
function busyNow() {
  const m = currentMapping();
  return !!(m && (m.active_job || startingFor === m.id));
}

async function refresh() {
  state = await api.get('/api/state');
  $('#config-path').textContent = state.config_path;
  $('#db-path').textContent = state.db_path || '';
  // Which code this is. The page comes out of the binary, so when the two
  // disagree about what exists, this is the line that says why.
  const build = $('#build');
  build.textContent = state.build || '';
  build.title = state.build_detail || '';
  if (selected !== null && !state.mappings.some((m) => m.id === selected)) {
    views.delete(selected);
    selected = null;
  }
  if (selected === null && state.mappings.length) goToMapping(state.mappings[0].id);
  renderSidebar();
  renderDetail();
  // A page that loads while a job is running must show that job, not an idle
  // mapping with a Compare button. This is what makes a reload reattach.
  const m = currentMapping();
  if (m && m.active_job && m.active_job !== streamJob) attach(m.active_job);
}

const currentMapping = () => state.mappings.find((m) => m.id === selected) || null;

// views remembers each mapping's comparison, what was ticked on it, and how
// its table was sorted and narrowed.
//
// Switching mapping used to throw all of that away, so coming back meant
// comparing again — and a comparison is a full scan of both sides, which on a
// share is minutes and on a sleeping drive is a spin-up. Looking at the other
// mapping for a moment should not cost that. Nothing here is written to disk:
// it lasts as long as the page does.
const views = new Map();

const blankView = () => ({
  comparison: null, picked: new Set(), outcome: null, comparedAt: 0,
  sortBy: 'path', sortAsc: true, filterText: '', grouped: true, collapsed: new Set(),
});

function stashView() {
  if (selected === null) return;
  views.set(selected, {
    comparison, picked, outcome, comparedAt, sortBy, sortAsc, filterText, grouped, collapsed,
  });
}

function loadView(id) {
  const v = views.get(id) || blankView();
  ({ comparison, picked, outcome, comparedAt, sortBy, sortAsc, filterText, grouped, collapsed } = v);
  // The anchor indexes into a row list that belongs to the table being left.
  anchorKey = null;
}

// goToMapping is the only way `selected` moves: it puts the current mapping's
// view away and brings out the one being moved to.
function goToMapping(id) {
  stashView();
  selected = id;
  loadView(id);
}

// forgetMapping drops what is remembered about a mapping. Its settings have
// changed, or it is new, so a remembered comparison describes a pair of folders
// that is no longer the pair the mapping names.
function forgetMapping(id) {
  views.delete(id);
  if (selected === id) loadView(id);
}

function selectMapping(id) {
  if (selected === id) return;
  goToMapping(id);
  renderSidebar();
  renderDetail();
}

/* ---------------------------------------------------------------- sidebar */

function renderSidebar() {
  put($('#connections'), ...state.connections.map((c) =>
    el('li', { dataset: { name: c.name } },
      el('div', { class: 'name' }, c.name,
        c.has_password ? null : el('span', { class: 'tag warn', text: 'no password' })),
      el('div', { class: 'sub', text: `${c.address}${c.username ? ' as ' + c.username : ' (guest)'}` }),
      el('div', { class: 'row' },
        el('button', { class: 'link', text: 'shares', onclick: (e) => { e.stopPropagation(); showShares(c.name); } }),
        el('button', { class: 'link', text: 'edit', onclick: (e) => { e.stopPropagation(); connectionSheet(c); } }),
        el('button', { class: 'link', text: 'remove', onclick: (e) => { e.stopPropagation(); removeConnection(c.name); } })))));

  put($('#mappings'), ...state.mappings.map((m) =>
    el('li', {
      class: m.id === selected ? 'active' : '',
      title: `${m.local_label}\n${m.remote_label}`,
      onclick: () => selectMapping(m.id),
    },
      el('div', { class: 'name' }, m.name,
        m.active_job ? el('span', { class: 'tag mod', text: 'working' }) : null),
      el('div', { class: 'sub', text: `${tail(m.local_label, 30)} ⇄ ${tail(m.remote_label, 30)}` }))));
}

/* ----------------------------------------------------------------- detail */

// headline is the one sentence that says where this mapping stands. It is the
// first thing on the page because "what is the situation" is the question
// someone opens this to answer, and the old layout made them infer it from a
// row of identically-weighted buttons.
function headline(m) {
  // The same words either side of the job id arriving: the live card below
  // carries the specific verb, and the headline should not flicker through a
  // second vocabulary on its way there.
  if (m.active_job || startingFor === m.id) return { text: 'Working…', cls: '' };
  if (!comparison) {
    // A sync that wrote something leaves the comparison describing folders
    // that have since changed, so it is dropped. "Not compared yet" sitting
    // directly above the report of what was just copied reads as though the
    // run never happened.
    if (outcome && outcome.kind === 'sync') return { text: 'Not compared since that run.', cls: 'dim' };
    return { text: 'Not compared yet.', cls: 'dim' };
  }

  // Count what still needs deciding from the rows, not from the status
  // counters: once a conflict has been resolved the row has an action and is
  // no longer waiting on anyone, but its status is still "changed on both
  // sides" and always will be. Only a truncated view falls back to the
  // counters, which are complete where the rows are not.
  const conflicts = comparison.truncated
    ? count(comparison.summary, 'conflict_modified', 'conflict_delete_modify',
            'modified', 'type_conflict', 'collision')
    : comparison.rows.filter((r) => r.action === 'conflict' && !r.absorbed_by).length;
  const actionable = comparison.rows.filter(isActionable).length;

  // A comparison kept across a mapping switch can be old enough to be wrong,
  // and the page should say so rather than present it as what is there now.
  // Nothing under a minute and a half is worth mentioning.
  const age = comparedAt && Date.now() - comparedAt > 90_000
    ? ` Compared ${ago(Math.round((Date.now() - comparedAt) / 1000))}.` : '';

  if (!actionable && !conflicts) return { text: 'Both sides match.' + age, cls: 'ok' };
  const parts = [];
  if (actionable) parts.push(plural(actionable, 'difference', 'differences'));
  if (conflicts) parts.push(`${plural(conflicts, 'conflict', 'conflicts')} to decide`);
  return { text: parts.join(', ') + '.' + age, cls: conflicts ? 'warn' : '' };
}

// count adds up named counters, treating an absent one as zero.
//
// A missing field makes a JavaScript sum NaN, and NaN is falsy, so a single
// omitted counter silently turns "1 conflict to decide" into "both sides
// match". The server no longer omits them; this makes the page safe anyway.
const count = (obj, ...names) => names.reduce((n, k) => n + (obj[k] || 0), 0);

const isActionable = (r) =>
  r.action && r.action !== 'none' && r.action !== 'conflict' && !r.absorbed_by;

// walkthrough is the first-run path. It renders only while no mapping exists,
// so steps two and three are always open — there is nothing to add or compare
// yet; step one checks itself off from the state on every render (a connection
// already added, no mapping yet), which is what makes arriving mid-way start
// at the right point without any saved "which step are you on".
function walkthrough() {
  const connDone = state.connections.length > 0;
  const step = (n, done) =>
    el('span', { class: `step-num${done ? ' done' : ''}`, text: done ? '✓' : String(n) });

  const connStep = el('div', { class: `wstep${connDone ? ' done' : ''}` },
    step(1, connDone),
    el('div', { class: 'wstep-body' },
      el('strong', { text: 'Connect to a share' }),
      el('div', { class: 'note', text: connDone
        ? 'You have a connection. More can be added any time under Connections on the left.'
        : 'Skip this step if both folders are on this computer.' }),
      // Plain button, not primary: this step is skippable, and the required
      // "Add a mapping" below carries the visual weight.
      connDone ? null : el('div', { class: 'row' },
        el('button', { text: 'Add a connection',
          onclick: () => connectionSheet(null) }))));

  const mappingStep = el('div', { class: 'wstep' },
    step(2, false),
    el('div', { class: 'wstep-body' },
      el('strong', { text: 'Add a mapping' }),
      el('div', { class: 'note', text:
        'Choose a folder here and a share — or another local folder — to keep it in step with.' }),
      el('div', { class: 'row' },
        el('button', { class: 'primary', text: 'Add a mapping',
          onclick: () => mappingSheet(null) }))));

  const compareStep = el('div', { class: 'wstep' },
    step(3, false),
    el('div', { class: 'wstep-body' },
      el('strong', { text: 'Compare' }),
      el('div', { class: 'note', text:
        'Runs automatically as soon as the mapping exists. Nothing else to press.' })));

  return el('div', { class: 'card walkthrough' },
    el('h3', { text: 'Get started' }),
    el('p', { class: 'note', text:
      'A mapping is a pair of folders to keep in step: one here, one on a share or another drive. ' +
      'Three steps, and the last one runs itself.' }),
    el('div', { class: 'walk' }, connStep, mappingStep, compareStep));
}

function renderDetail() {
  const m = currentMapping();
  const d = $('#detail');
  if (!m) {
    put(d, walkthrough());
    return;
  }

  const h = headline(m);
  const busy = busyNow();

  put(d,
    el('div', { class: 'head' },
      el('div', {},
        el('h2', { class: 'title' }, m.name,
          m.propagate_deletes ? el('span', { class: 'tag del', text: 'deletes propagate' }) : null,
          m.case_policy === 'sensitive' ? el('span', { class: 'tag', text: 'case sensitive' }) : null),
        el('div', { class: 'sides', title: `${m.local_label}\n${m.remote_label}` },
          el('span', { text: m.local_label }), ' ⇄ ', el('span', { text: m.remote_label }))),
      el('div', { class: 'row' },
        el('button', {
          class: 'primary big', disabled: busy,
          text: comparison ? 'Compare again' : 'Compare',
          onclick: () => run('diff'),
        }),
        el('button', { class: 'icon', text: '⋯', title: 'more actions', disabled: busy, onclick: toggleAdvanced }))),

    el('p', { class: `headline ${h.cls}`, text: h.text }),
    baselineNote(m),
    advancedPanel(m, busy),
    el('div', { id: 'live' }),
    el('div', { id: 'out' }),
    el('div', { id: 'bar' }));

  renderLive();
  renderOut();
}

// baselineNote explains the baseline where it matters instead of printing a
// row count and leaving the reader to work out why it exists.
function baselineNote(m) {
  if (m.baseline_count) {
    return el('p', { class: 'note' },
      `Baseline: ${plural(m.baseline_count, 'path', 'paths')}. A file that disappears from one side is recognised as deleted rather than copied back.`);
  }
  const matched = comparison && !comparison.rows.some(isActionable);
  return el('div', { class: 'note banner' },
    el('span', {}, 'No baseline yet, so a file on one side only is treated as new and never as deleted.'),
    el('button', {
      class: matched ? 'primary' : '',
      text: 'Record both sides as in sync',
      onclick: adoptBaseline,
    }));
}

let advancedOpen = false;
function toggleAdvanced() {
  advancedOpen = !advancedOpen;
  const p = $('#advanced');
  if (p) p.classList.toggle('hidden', !advancedOpen);
}

function advancedPanel(m, busy) {
  const subpath = el('input', {
    type: 'text', id: 'subpath', placeholder: 'the whole mapping',
    value: lastSubpath[m.id] || '',
  });
  subpath.addEventListener('change', () => { lastSubpath[m.id] = subpath.value.trim(); });

  const btn = (label, fn, title) =>
    el('button', { text: label, title, disabled: busy, onclick: fn });

  return el('div', { id: 'advanced', class: advancedOpen ? 'card' : 'card hidden' },
    el('div', { class: 'row' },
      el('label', { class: 'check' }, 'only this folder', subpath),
      el('label', { class: 'check' }, el('input', { type: 'checkbox', id: 'opt-same' }), 'list unchanged files too'),
      el('label', { class: 'check' }, el('input', { type: 'checkbox', id: 'opt-renames' }), 'detect renames'),
      el('label', { class: 'check' }, el('input', { type: 'checkbox', id: 'opt-verify' }), 'hash every copy')),
    el('div', { class: 'row' },
      btn('Count files', () => run('scan'), 'walk both sides and report totals, without comparing'),
      btn('Dry run everything', () => run('sync', { apply: false }), 'show what a full sync would do, changing nothing'),
      btn('Finish interrupted run', () => run('recover'), 'reconcile anything a crash left half-done'),
      btn('History', () => showJournal(m.id), 'what has been done, and undo'),
      btn('Clear baseline', () => clearBaseline(m.id)),
      el('button', { text: 'Edit mapping', disabled: busy, onclick: () => mappingSheet(m) }),
      el('button', { class: 'danger', text: 'Remove mapping', disabled: busy, onclick: () => removeMapping(m.id) })));
}

const lastSubpath = {};
const opt = (id) => { const n = document.getElementById(id); return n ? n.checked : false; };

async function run(kind, extra = {}) {
  const m = currentMapping();
  if (!m) return;
  const body = {
    mapping_id: m.id,
    subpath: (document.getElementById('subpath') || {}).value?.trim() || '',
    include_same: opt('opt-same'),
    renames: opt('opt-renames'),
    verify: opt('opt-verify'),
    ...extra,
  };
  if (kind === 'diff') comparison = null;
  outcome = null;
  startingFor = m.id;
  startingKind = kind;
  // Redraw at once, so the table and bar of the run just started disappear
  // now rather than when the request returns, and so the headline, the
  // buttons and the live card report the run before the server has answered.
  // renderOut and renderActivity only: a full renderDetail would rebuild the
  // advanced panel and discard a subpath the user typed but has not blurred.
  renderOut();
  renderActivity();
  try {
    const job = await api.post(`/api/run/${kind}`, body);
    await refresh();
    attach(job.id);
  } catch (err) {
    handle(err, () => run(kind, extra));
  } finally {
    startingFor = null;
    startingKind = '';
    renderActivity();
  }
}

// renderActivity repaints only what reports whether something is running: the
// headline, the buttons that must not start a second run, and the live card.
// It is the partial counterpart to renderDetail, for the same reason run()
// avoids renderDetail — an unblurred subpath must survive.
function renderActivity() {
  const m = currentMapping();
  if (!m) return;
  const busy = busyNow();
  for (const b of document.querySelectorAll('#detail .head button, #advanced button')) {
    b.disabled = busy;
  }
  const h = document.querySelector('#detail .headline');
  if (h) {
    const t = headline(m);
    h.textContent = t.text;
    h.className = `headline ${t.cls}`;
  }
  renderLive();
  renderBar();
}

async function adoptBaseline() {
  if (!await confirmSheet('Record both sides as in sync',
    'Every path that is already identical on both sides is recorded as synced. Nothing is copied or deleted, ' +
    'and anything that differs is left alone. After this, a file that disappears from one side is recognised ' +
    'as a deletion instead of being copied back.')) return;
  run('adopt');
}

async function clearBaseline(id) {
  if (!await confirmSheet('Clear the baseline',
    'The record of what both sides looked like when they were last in sync is discarded. ' +
    'Until you record a new one, deletions cannot be detected and a file on one side only is treated as new.',
    'Clear', true)) return;
  try { await api.post('/api/baseline/clear', { mapping_id: id }); comparison = null; refresh(); }
  catch (err) { toast(err.message); }
}

/* ------------------------------------------------------------- job stream */

function attach(jobId) {
  if (stream) { stream.close(); stream = null; }
  streamJob = jobId;
  live = null;
  let from = 0;

  const open = () => {
    stream = new EventSource(`/api/jobs/${jobId}/events?from=${from}`);
    stream.onmessage = (ev) => {
      const f = JSON.parse(ev.data);
      from = f.seq + 1;
      if (f.kind === 'event') { live = f.event; renderLive(); }
      else if (f.kind === 'state') onJobState(jobId);
    };
    // A gap means the tail we missed has been evicted. The counters in the
    // job's own state are still correct, so rebuild from those rather than
    // pretending the partial stream is the whole story.
    stream.addEventListener('gap', () => onJobState(jobId));
    stream.addEventListener('end', () => { stream.close(); stream = null; onJobState(jobId); });
    stream.onerror = () => { /* EventSource reconnects on its own, resuming at `from`. */ };
  };
  open();
  onJobState(jobId);
}

async function onJobState(jobId) {
  let job;
  try { job = await api.get(`/api/jobs/${jobId}`); } catch { return; }
  if (job.state === 'awaiting_confirmation') { askApproval(job); return; }

  if (job.state !== 'running') {
    if (stream) { stream.close(); stream = null; }
    if (streamJob === jobId) { streamJob = null; live = null; }
    if (job.state === 'failed') toast(job.error || 'that did not work');

    if (job.kind === 'diff' && job.state === 'done' && job.result) {
      comparison = job.result;
      // Nothing starts ticked. A comparison runs to a thousand rows on a real
      // share, and at that length the reading that changes nothing has to be
      // the one that takes no work: you arm what you want rather than disarm
      // what you do not. The header box still arms everything in one click.
      picked = new Set();
      anchorKey = null;
      outcome = null;
      comparedAt = Date.now();
    } else if (job.state !== 'done' || job.kind !== 'diff') {
      outcome = job;
      // A sync changes what the comparison described, so the old one is stale.
      if (job.kind === 'sync' && !job.result?.dry_run) comparison = null;
    }
    await refresh();
    return;
  }
  renderLive();
}

function renderLive() {
  const host = document.getElementById('live');
  if (!host) return;
  if (!streamJob) {
    // Between asking for a run and the job id coming back there is no stream
    // to show. Say that a run is starting rather than leaving a blank gap: on
    // a share the gap is long enough to read as a button that did nothing.
    put(host, startingFor !== selected ? null
      : el('div', { class: 'card live' },
          el('strong', { text: STARTING[startingKind] || 'Working…' })));
    return;
  }

  const e = live || {};
  const counts = [];
  if (e.dirs_done) counts.push(`${e.dirs_done} folders`);
  if (e.files_done) counts.push(`${e.files_done} files`);
  if (e.bytes_done) counts.push(bytes(e.bytes_done));

  put(host, el('div', { class: 'card live' },
    el('div', { class: 'row' },
      el('strong', { text: PHASE[e.phase] || 'working' }),
      e.side ? el('span', { class: 'tag', text: e.side }) : null,
      el('span', { class: 'progress', text: counts.join('  ·  ') }),
      el('button', { class: 'danger', text: 'Stop', onclick: cancelJob })),
    el('div', { class: 'progress' }, el('span', { class: 'path', text: e.relpath || '' })),
    e.message ? el('div', { class: 'note', text: e.message }) : null));
}

// STARTING names a run between the click and the job's first progress event.
// PHASE below names it after that, from what the job itself reports.
const STARTING = {
  diff: 'comparing…', scan: 'counting…', sync: 'working…',
  recover: 'finishing the interrupted run…', adopt: 'recording both sides…',
};

const PHASE = {
  connect: 'connecting', enum: 'listing shares', scan: 'looking at both sides',
  diff: 'comparing', copy: 'copying', verify: 'verifying', rename: 'renaming',
  replace: 'replacing', delete: 'deleting', cleanup: 'tidying up',
};

async function cancelJob() {
  if (!streamJob) return;
  try { await api.post(`/api/jobs/${streamJob}/cancel`); } catch (err) { toast(err.message); }
}

/* ------------------------------------------------------------- comparison */

function renderOut() {
  const host = document.getElementById('out');
  if (!host) return;
  put(host);
  if (outcome) add(host, outcomeCard(outcome));
  if (comparison) add(host, compareTable(comparison));
  else { shown = []; rowNodes.clear(); headTick = null; }
  renderBar();
  renderTally();
}

// listed is the comparison's rows minus the ones the "list unchanged files
// too" switch is hiding. Both the table and the tally count from it, so the
// two can never disagree about how many rows there are.
const listed = (d) => d.rows.filter((r) => r.status !== 'same' || opt('opt-same'));

// SORTS maps a column to what its rows are ordered by. Grouping is the point
// at a thousand rows: ordering by what happens puts every deletion together,
// and one shift-click then covers the lot.
const SORTS = {
  action: (r) => actionText(r.action),
  status: (r) => (STATUS[r.status] || [r.status])[0],
  local: (r) => (r.local ? r.local.size : -1),
  remote: (r) => (r.remote ? r.remote.size : -1),
  path: (r) => r.path.toLowerCase(),
};

// arrange narrows the rows to the filter and puts them in the asked-for order.
// Everything that acts on a range — the header box, a shift-click — works on
// what this returns, so what they do is always what is on screen.
function arrange(rows) {
  const needle = filterText.trim().toLowerCase();
  const kept = needle ? rows.filter((r) => r.path.toLowerCase().includes(needle)) : rows.slice();
  const key = SORTS[sortBy] || SORTS.path;
  const dir = sortAsc ? 1 : -1;
  kept.sort((a, b) => {
    const ka = key(a), kb = key(b);
    if (ka < kb) return -dir;
    if (ka > kb) return dir;
    // Ties fall back to path, so a column with a handful of distinct values is
    // still readable inside each group instead of in arrival order.
    const pa = a.path.toLowerCase(), pb = b.path.toLowerCase();
    return pa < pb ? -1 : pa > pb ? 1 : 0;
  });
  return kept;
}

// sectionsOf gathers rows into folder sections, keeping the order they are
// already in. The chosen sort therefore decides both the order inside a
// section and, by where its first row lands, the order of the sections.
function sectionsOf(rows) {
  const out = [];
  const byDir = new Map();
  for (const r of rows) {
    const cut = r.path.lastIndexOf('/');
    const dir = cut < 0 ? '' : r.path.slice(0, cut);
    let g = byDir.get(dir);
    if (!g) { g = { dir, rows: [] }; byDir.set(dir, g); out.push(g); }
    g.rows.push(r);
  }
  return out;
}

// sectionRow is a folder's heading: fold it away, or take the whole folder in
// one tick. Collapsing is only a matter of what is drawn — a folded section's
// rows are still in the list a range runs over and still counted by the tally,
// because a row that has been put out of sight has not been deselected.
function sectionRow(g, cols) {
  const open = !collapsed.has(g.dir);
  const live = g.rows.filter(isActionable);
  const on = live.filter((r) => picked.has(r.match_key)).length;

  const tick = el('input', {
    type: 'checkbox', disabled: !live.length,
    title: live.length ? 'select this folder' : 'nothing here can be acted on',
  });
  tick.checked = live.length > 0 && on === live.length;
  tick.indeterminate = on > 0 && on < live.length;
  tick.addEventListener('click', () => setPicked(g.rows, tick.checked));
  if (live.length) groupNodes.set(g.dir, { tick, rows: g.rows });

  const size = g.rows.reduce(
    (n, r) => n + ((r.local && r.local.size) || (r.remote && r.remote.size) || 0), 0);

  return el('tr', { class: 'group' },
    el('td', { class: 'tick' }, tick),
    el('td', { colspan: String(cols - 1) },
      el('button', {
        class: 'caret', text: open ? '▾' : '▸',
        title: open ? 'fold this folder away' : 'show this folder',
        onclick: () => {
          if (open) collapsed.add(g.dir); else collapsed.delete(g.dir);
          renderOut();
        },
      }),
      el('span', { class: 'gdir', text: g.dir || 'the top level' }),
      el('span', { class: 'dim', text: ` ${plural(g.rows.length, 'row', 'rows')} · ${bytes(size)}` })));
}

// refreshSections re-reads the heading ticks after a change to the selection,
// so a folder whose rows were taken one at a time still shows as whole.
function refreshSections() {
  for (const { tick, rows } of groupNodes.values()) {
    const live = rows.filter(isActionable);
    const on = live.filter((r) => picked.has(r.match_key)).length;
    tick.checked = live.length > 0 && on === live.length;
    tick.indeterminate = on > 0 && on < live.length;
  }
}

// sortHead is a column heading you can order by. The button carries the label
// so it is reachable from the keyboard; the arrow says which way it is going.
function sortHead(label, key, cls) {
  const on = sortBy === key;
  return el('th', { class: `sortable${cls ? ' ' + cls : ''}${on ? ' sorted' : ''}` },
    el('button', {
      class: 'sortbtn', text: label, title: `order by ${label}`,
      onclick: () => {
        if (sortBy === key) sortAsc = !sortAsc;
        else { sortBy = key; sortAsc = true; }
        anchorKey = null;   // the list its index pointed into is about to change
        renderOut();
      },
    }),
    on ? el('span', { class: 'arrow', text: sortAsc ? '▲' : '▼' }) : null);
}

// setPicked applies one state to a list of rows and repaints only those rows.
// A range over a thousand of them must not rebuild the table, so the boxes and
// the strike-through are set in place.
function setPicked(rows, on) {
  for (const r of rows) {
    if (!isActionable(r)) continue;
    if (on) picked.add(r.match_key); else picked.delete(r.match_key);
    const n = rowNodes.get(r.match_key);
    if (n) { n.tick.checked = on; n.tr.classList.toggle('on', on); }
  }
  refreshSections();
  renderBar();
  renderTally();
}

// renderTally is the running count under the filter, and the state of the
// header box. It says when a filter is hiding rows that are selected, because
// Apply acts on everything selected and not only on what is on screen.
function renderTally() {
  const host = document.getElementById('tally');
  if (!host || !comparison) return;
  const live = shown.filter(isActionable);
  const on = live.filter((r) => picked.has(r.match_key)).length;
  if (headTick) {
    headTick.checked = live.length > 0 && on === live.length;
    headTick.indeterminate = on > 0 && on < live.length;
  }
  const total = listed(comparison).length;
  const parts = [];
  if (shown.length !== total) parts.push(`showing ${num(shown.length)} of ${num(total)}`);
  parts.push(picked.size ? `${num(picked.size)} selected` : 'nothing selected yet');
  const hidden = picked.size - on;
  if (hidden > 0) parts.push(`${num(hidden)} not shown`);
  host.textContent = parts.join(' · ');
}

function compareTable(d) {
  const all = listed(d);
  shown = [];
  rowNodes.clear();
  groupNodes.clear();
  headTick = null;
  if (!all.length) {
    return el('div', { class: 'card' }, el('p', { class: 'ok', text: 'Nothing to do — both sides match.' }));
  }

  const ordered = arrange(all);
  const sections = grouped ? sectionsOf(ordered) : null;
  // With sections on, the order rows appear in is the order the sections put
  // them in, and that is the order a range has to follow.
  shown = sections ? sections.flatMap((g) => g.rows) : ordered;

  const head = el('input', { type: 'checkbox', title: 'select everything shown' });
  headTick = head;
  head.addEventListener('click', () => setPicked(shown, head.checked));

  const group = el('input', { type: 'checkbox', id: 'opt-group' });
  group.checked = grouped;
  group.addEventListener('change', () => { grouped = group.checked; renderOut(); });

  // One control, because the only thing worth doing to every section at once
  // is the opposite of whatever most of them are.
  const anyOpen = sections ? sections.some((g) => !collapsed.has(g.dir)) : false;
  const foldAll = el('button', {
    class: 'linkish', text: anyOpen ? 'fold all' : 'show all',
    onclick: () => {
      if (anyOpen) for (const g of sections) collapsed.add(g.dir);
      else collapsed.clear();
      renderOut();
    },
  });

  const filter = el('input', {
    type: 'search', id: 'row-filter', placeholder: 'filter by path', value: filterText,
  });
  // Re-filter on a pause, not on a keystroke: rebuilding a thousand rows per
  // letter is slow enough to swallow typing. Focus and caret are put back
  // because the input the user is typing into is one of the rebuilt nodes.
  filter.addEventListener('input', () => {
    clearTimeout(filterTimer);
    filterTimer = setTimeout(() => {
      filterText = filter.value;
      anchorKey = null;
      renderOut();
      const again = document.getElementById('row-filter');
      if (again) { again.focus(); again.setSelectionRange(again.value.length, again.value.length); }
    }, 150);
  });

  return el('div', { class: 'card' },
    d.truncated ? el('p', { class: 'warn', text:
      `Showing the first ${num(d.rows.length)} of ${num(d.total)} rows. Narrow it with "only this folder" under ⋯.` }) : null,
    el('div', { class: 'rowtools' }, filter,
      el('label', { class: 'check' }, group, 'by folder'),
      sections && sections.length > 1 ? foldAll : null,
      el('span', { class: 'tally', id: 'tally' }),
      el('span', { class: 'hint', text: 'shift-click a box to carry it across a range' })),
    el('div', { class: 'tablewrap' }, el('table', {},
      el('thead', {}, el('tr', {},
        el('th', { class: 'tick' }, head),
        sortHead('what happens', 'action'),
        sortHead('why', 'status'),
        sortHead('here', 'local', 'num'),
        sortHead('far side', 'remote', 'num'),
        sortHead('path', 'path'))),
      el('tbody', {}, sections
        ? sections.flatMap((g) => [
            sectionRow(g, 6),
            ...(collapsed.has(g.dir) ? [] : g.rows.map(rowNode)),
          ])
        : shown.map(rowNode)))));
}

function rowNode(r) {
  const act = isActionable(r);
  const tick = el('input', { type: 'checkbox', disabled: !act });
  tick.checked = act && picked.has(r.match_key);

  // click, not change: only a mouse event carries shiftKey, and by the time it
  // fires the box already holds the state the user just asked for, which is the
  // state a range should be given.
  tick.addEventListener('click', (e) => {
    const on = tick.checked;
    if (e.shiftKey && anchorKey !== null && anchorKey !== r.match_key) {
      const i = shown.findIndex((x) => x.match_key === anchorKey);
      const j = shown.findIndex((x) => x.match_key === r.match_key);
      if (i >= 0 && j >= 0) {
        setPicked(shown.slice(Math.min(i, j), Math.max(i, j) + 1), on);
        // The anchor stays where it was, so a second shift-click redraws the
        // range from the same end rather than walking the start along with it.
        return;
      }
    }
    setPicked([r], on);
    anchorKey = r.match_key;
  });
  // Shift-clicking otherwise drags the document selection across every row the
  // range covers, which leaves the table looking like one long highlight.
  tick.addEventListener('mousedown', (e) => { if (e.shiftKey) e.preventDefault(); });

  const tr = el('tr', { class: act && tick.checked ? 'on' : '' },
    el('td', { class: 'tick' }, act ? tick : null),
    el('td', {}, r.action === 'conflict' ? resolveButtons(r) : actionLabel(r.action)),
    el('td', {}, statusTag(r.status)),
    el('td', { class: 'num', text: r.local ? bytes(r.local.size) : '—' }),
    el('td', { class: 'num', text: r.remote ? bytes(r.remote.size) : '—' }),
    el('td', { class: 'path' }, r.path,
      r.rename_from ? el('div', { class: 'note', text: `was ${r.rename_from}` }) : null,
      r.note ? el('div', { class: 'note', text: r.note }) : null));
  if (act) rowNodes.set(r.match_key, { tr, tick });
  return tr;
}

function resolveButtons(row) {
  const mk = (label, res) => el('button', {
    class: 'link', text: label,
    onclick: async () => {
      try {
        await api.post('/api/resolve', { mapping_id: selected, path: row.path, resolution: res });
        toast(`Will keep ${res === 'prefer_local' ? 'the copy here' : res === 'prefer_remote' ? 'the far side copy' : 'both, untouched'}.`, 'ok');
        run('diff');
      } catch (err) { handle(err); }
    },
  });
  return el('div', { class: 'decide' },
    el('span', { class: 'tag conflict', text: 'needs your decision' }),
    el('div', { class: 'row' },
      mk('keep this one', 'prefer_local'),
      mk('keep the far side', 'prefer_remote'),
      mk('leave both', 'skip')));
}

// renderBar is the commitment point: it says exactly what will happen to how
// many files, and it is the only place a write can start.
function renderBar() {
  const host = document.getElementById('bar');
  if (!host) return;
  if (!comparison) { put(host); return; }

  const chosen = comparison.rows.filter((r) => isActionable(r) && picked.has(r.match_key));
  if (!chosen.length) { put(host); return; }

  const n = { copy: 0, del: 0, bytesToCopy: 0, dirs: 0 };
  for (const r of chosen) {
    if (r.action.startsWith('copy')) {
      const src = r.action === 'copy_to_remote' ? r.local : r.remote;
      if (src && src.kind === 'dir') n.dirs++;
      else { n.copy++; n.bytesToCopy += src ? src.size : 0; }
    } else if (r.action.startsWith('delete')) n.del++;
  }
  const parts = [];
  if (n.copy) parts.push(plural(n.copy, 'file', 'files'));
  if (n.dirs) parts.push(plural(n.dirs, 'folder', 'folders'));
  if (n.del) parts.push(plural(n.del, 'deletion', 'deletions'));

  put(host, el('div', { class: 'actionbar' },
    el('span', {}, `${parts.join(', ')}`,
      n.bytesToCopy ? el('span', { class: 'dim', text: ` · ${bytes(n.bytesToCopy)}` }) : null),
    el('div', { class: 'row' },
      // A sync leaves the comparison on screen, so without this the bar stays
      // live while the sync it started is running.
      el('button', { text: 'Preview', disabled: busyNow(),
        title: 'show exactly what would happen, changing nothing',
        onclick: () => applyPicked(false) }),
      el('button', { class: 'primary', disabled: busyNow(),
        text: `Apply ${plural(chosen.length, 'change', 'changes')}`,
        onclick: () => applyPicked(true) }))));
}

function applyPicked(apply) {
  // A Compare in flight has cleared the table already; a handler that outruns
  // the render must not throw on what is no longer there.
  if (!comparison || busyNow()) return;
  // The action each row was showing travels with it. If the file changed in
  // the meantime and the plan now proposes something else, the server reports
  // that row and refuses it rather than doing something unasked.
  const only = comparison.rows
    .filter((r) => isActionable(r) && picked.has(r.match_key))
    .map((r) => ({ match_key: r.match_key, action: r.action, display: r.path }));
  run('sync', { apply, only });
}

/* -------------------------------------------------------------- outcomes */

function outcomeCard(job) {
  const r = job.result;
  if (job.state === 'cancelled') return el('div', { class: 'card' }, el('p', { class: 'warn', text: 'Stopped.' }));
  if (job.state === 'failed') return el('div', { class: 'card' }, el('p', { class: 'bad', text: job.error }));
  if (!r) return null;

  switch (job.kind) {
    case 'scan':
      return el('div', { class: 'card' }, scanLine(r.local), scanLine(r.remote));
    case 'sync':
      return syncCard(r);
    case 'adopt':
      return el('div', { class: 'card' },
        el('p', { class: 'ok' }, `Recorded ${plural(r.adopted, 'path', 'paths')} as in sync.`),
        (r.differing || r.one_sided) ? el('p', { class: 'note' },
          `Left alone: ${plural(r.differing, 'path that differs', 'paths that differ')}, ` +
          `${plural(r.one_sided, 'path on one side only', 'paths on one side only')}.`) : null);
    case 'recover':
      return recoveryCard(r);
    default:
      return null;
  }
}

function scanLine(s) {
  if (!s) return null;
  return el('p', {},
    el('strong', { text: s.side === 'local' ? 'here' : 'far side' }), ': ',
    `${plural(s.files, 'file', 'files')} in ${plural(s.dirs, 'folder', 'folders')}, `,
    `${bytes(s.bytes)}, in ${ms(s.duration_ms)}`,
    s.skipped ? el('span', { class: 'warn', text: ` · ${plural(s.skipped, 'entry', 'entries')} skipped` }) : null,
    s.collisions ? el('span', { class: 'bad', text: ` · ${plural(s.collisions, 'name collision', 'name collisions')}` }) : null);
}

function selectionNotes(sel) {
  if (!sel || (!sel.missing?.length && !sel.mismatched?.length)) return null;
  return el('div', { class: 'note' },
    sel.missing?.length ? el('p', { class: 'warn' },
      `${plural(sel.missing.length, 'file', 'files')} you picked no longer needed syncing and ${sel.missing.length === 1 ? 'was' : 'were'} skipped.`) : null,
    sel.mismatched?.length ? el('div', {},
      el('p', { class: 'warn' },
        `${plural(sel.mismatched.length, 'file', 'files')} changed after you picked ${sel.mismatched.length === 1 ? 'it' : 'them'}, so ${sel.mismatched.length === 1 ? 'it was' : 'they were'} skipped:`),
      el('ul', {}, sel.mismatched.map((m) => el('li', { class: 'path' },
        `${m.path} — you chose ${actionText(m.wanted)}, it is now ${actionText(m.now)}`)))) : null);
}

function syncCard(r) {
  const out = el('div', { class: 'card' });
  if (r.recovery) add(out, recoveryCard(r.recovery));
  if (r.aborted) { add(out, el('p', { class: 'warn', text: 'Cancelled. Nothing was changed.' })); return out; }

  const rep = r.report;
  if (rep) {
    const parts = [];
    if (rep.copied) parts.push(plural(rep.copied, 'file copied', 'files copied'));
    if (rep.created_dirs) parts.push(plural(rep.created_dirs, 'folder created', 'folders created'));
    if (rep.deleted) parts.push(plural(rep.deleted, 'file deleted', 'files deleted'));
    if (!parts.length) parts.push('nothing to do');
    add(out, el('p', { class: rep.dry_run ? '' : 'ok' },
      el('strong', { text: rep.dry_run ? 'Preview: ' : 'Done. ' }),
      parts.join(', '),
      rep.bytes ? ` — ${bytes(rep.bytes)}` : '',
      rep.duration_ns ? ` in ${ms(Math.round(rep.duration_ns / 1e6))}` : ''));
    if (rep.dry_run) add(out, el('p', { class: 'note', text: 'Nothing was written.' }));
    if (rep.skipped) add(out, el('p', { class: 'warn', text:
      `${plural(rep.skipped, 'path was', 'paths were')} skipped because they still need a decision.` }));
    if (rep.failures?.length) {
      add(out, el('table', {},
        el('thead', {}, el('tr', {}, el('th', { text: 'failed' }), el('th', { text: 'why' }))),
        el('tbody', {}, rep.failures.map((f) => el('tr', {},
          el('td', { class: 'path', text: f.path }),
          el('td', { class: 'bad', text: f.error }))))));
    }
  }
  add(out, selectionNotes(r.selection));
  if (r.plan?.actions?.length) {
    add(out, el('details', {}, el('summary', { text: 'what it did, step by step' }), planList(r.plan)));
  }
  return out;
}

function planList(p) {
  const pending = p.actions.filter((a) => a.status === 'pending');
  const blocked = p.actions.filter((a) => a.status === 'blocked');
  return el('div', {},
    pending.length ? el('table', {}, el('tbody', {}, pending.slice(0, 500).map((a) => el('tr', {},
      el('td', {}, actionLabel(a.action)),
      el('td', { class: 'num', text: a.bytes_total ? bytes(a.bytes_total) : '' }),
      el('td', { class: 'path', text: a.display_path }))))) : null,
    blocked.length ? el('p', { class: 'warn', text:
      `${plural(blocked.length, 'path was', 'paths were')} left alone because they need a decision.` }) : null);
}

function recoveryCard(rep) {
  if (!rep || (!rep.outcomes?.length && !rep.quarantined?.length)) {
    return el('p', { text: 'Nothing was left half-done.' });
  }
  const line = (o) => el('tr', {},
    el('td', { class: 'path', text: o.path || o.display_path || '' }),
    el('td', { text: o.outcome || o.resolution || '' }),
    el('td', { class: 'note', text: o.detail || o.reason || '' }));
  return el('div', {},
    el('h3', { text: 'Interrupted work' }),
    rep.outcomes?.length ? el('table', {}, el('tbody', {}, rep.outcomes.map(line))) : null,
    rep.quarantined?.length ? el('div', {},
      el('p', { class: 'bad', text:
        `${plural(rep.quarantined.length, 'path', 'paths')} could not be settled safely and ${rep.quarantined.length === 1 ? 'was' : 'were'} set aside untouched.` }),
      el('table', {}, el('tbody', {}, rep.quarantined.map(line)))) : null);
}

/* ----------------------------------------------------------------- sheets */

// Sheets can stack, but only where one is deliberately opened on top of
// another. openSheet starts a fresh stack, so a sheet raised by something the
// user did not ask for — an approval that arrives while a picker is open, or
// the same approval announced twice — replaces what is there instead of
// burying it behind a close the user then has to press twice.
const sheetStack = [];

function show(nodes) {
  put($('#sheet'), ...nodes);
  $('#modal').classList.remove('hidden');
}

function openSheet(...nodes) {
  sheetStack.length = 0;
  show(nodes);
}

// openSubSheet opens one step of a sheet the user is already in: the folder
// picker from the mapping form, the password prompt from the picker. Replacing
// the sheet underneath would destroy it, so choosing a folder used to write the
// path into a field no longer on the page and drop the user back to the mapping
// list with everything they had typed gone. The nodes are kept rather than
// re-rendered, so the form comes back exactly as it was left.
function openSubSheet(...nodes) {
  if (!$('#modal').classList.contains('hidden')) sheetStack.push([...$('#sheet').childNodes]);
  show(nodes);
}

// closeSheet backs out one level: Escape and the backdrop close the picker and
// leave the form, and only the last level hides the modal.
function closeSheet() {
  const sheet = $('#sheet');
  const under = sheetStack.pop();
  if (under) { put(sheet, ...under); return; }
  $('#modal').classList.add('hidden');
  put(sheet);
}

// setField fills a field on the user's behalf. Assigning .value fires no
// input event, and the mapping form's Save button is enabled by one, so a
// path chosen in the picker would otherwise leave Save greyed out with
// nothing on screen to say why.
function setField(input, value) {
  input.value = value;
  input.dispatchEvent(new Event('input', { bubbles: true }));
}

function field(label, input) {
  return el('label', { class: 'field' }, el('span', { text: label }), input);
}

function confirmSheet(title, body, confirmLabel = 'Continue', danger = false) {
  return new Promise((resolve) => {
    openSheet(
      el('h3', { text: title }),
      el('p', {}, body),
      el('div', { class: 'row' },
        el('button', {
          class: danger ? 'danger' : 'primary', text: confirmLabel,
          onclick: () => { closeSheet(); resolve(true); },
        }),
        el('button', { text: 'Cancel', onclick: () => { closeSheet(); resolve(false); } })));
  });
}

function askPassword(connection) {
  return new Promise((resolve) => {
    const input = el('input', { type: 'password', autofocus: true });
    const done = (v) => { closeSheet(); resolve(v); };
    openSubSheet(
      el('h3', { text: `Password for ${connection}` }),
      el('p', { class: 'note', text:
        'Held in memory for as long as this server runs. It is never written to the config file.' }),
      field('password', input),
      el('div', { class: 'row' },
        el('button', { class: 'primary', text: 'Use it', onclick: () => done(input.value) }),
        el('button', { text: 'Cancel', onclick: () => done(null) })));
    input.addEventListener('keydown', (e) => { if (e.key === 'Enter') done(input.value); });
  });
}

// planSummaryText counts by entry kind, not by the plan's own counters.
//
// The summary a plan carries counts a folder that has to be created as a copy,
// because to the engine it is one. Saying "3 files" when one of them is a
// folder is the kind of small lie that makes someone distrust the real numbers.
function planSummaryText(p) {
  let files = 0, dirs = 0, bytes_ = 0;
  for (const a of p.actions) {
    if (a.status !== 'pending') continue;
    if (!a.action.startsWith('copy')) continue;
    if (a.kind === 'dir') dirs++;
    else { files++; bytes_ += a.bytes_total || 0; }
  }
  const dels = p.summary.delete_local + p.summary.delete_remote;
  const parts = [];
  if (files) parts.push(plural(files, 'file to copy', 'files to copy'));
  if (dirs) parts.push(plural(dirs, 'folder to create', 'folders to create'));
  if (dels) parts.push(plural(dels, 'file to delete', 'files to delete'));
  if (!parts.length) return 'Nothing to do.';
  return parts.join(', ') + (bytes_ ? ` — ${bytes(bytes_)}` : '');
}

// askApproval is the gate before anything is written. The job is holding the
// mapping lock while this is open, so the plan on screen is the plan that runs.
function askApproval(job) {
  const p = job.result?.plan;
  if (!p) return;
  const sel = job.result?.selection;
  const destructive = p.summary.delete_local + p.summary.delete_remote;
  const pending = p.actions.filter((a) => a.status === 'pending');

  openSheet(
    el('h3', { text: 'Apply this?' }),
    el('p', { text: planSummaryText(p) }),
    selectionNotes(sel),
    destructive ? el('p', { class: 'bad' },
      `${plural(destructive, 'file will be deleted', 'files will be deleted')}. `,
      'Deleted files go to .sync-trash and can be brought back from History.') : null,
    p.has_baseline ? null : el('p', { class: 'warn', text:
      'No baseline, so a file on one side only is being treated as new, never as deleted.' }),
    el('div', { class: 'browser' }, pending.slice(0, 300)
      .map((a) => el('div', {}, actionLabel(a.action), ' ', a.display_path))),
    el('div', { class: 'row actions' },
      el('button', {
        class: 'primary', text: 'Apply',
        onclick: async () => { closeSheet(); await api.post(`/api/jobs/${job.id}/confirm`, { approve: true }); },
      }),
      el('button', {
        text: 'Cancel',
        onclick: async () => { closeSheet(); await api.post(`/api/jobs/${job.id}/confirm`, { approve: false }); },
      })));
}

function connectionSheet(existing) {
  const c = existing || { name: '', host: '', port: 445, username: '', domain: '', anonymous: false };
  const name = el('input', { type: 'text', value: c.name, readonly: !!existing });
  const host = el('input', { type: 'text', value: c.host });
  const port = el('input', { type: 'number', value: String(c.port || 445) });
  const user = el('input', { type: 'text', value: c.username || '' });
  const domain = el('input', { type: 'text', value: c.domain || '' });
  const anon = el('input', { type: 'checkbox' });
  anon.checked = !!c.anonymous;
  const pass = el('input', { type: 'password', placeholder: existing ? 'unchanged' : '' });

  openSheet(
    el('h3', { text: existing ? `Edit ${c.name}` : 'Add connection' }),
    field('name', name), field('host', host), field('port', port),
    field('username', user), field('domain (optional)', domain),
    el('label', { class: 'check' }, anon, 'guest / anonymous'),
    field('password', pass),
    el('p', { class: 'note', text: 'The password stays in memory only; the config file never holds it.' }),
    el('div', { class: 'row actions' },
      el('button', {
        class: 'primary', text: 'Save',
        onclick: async () => {
          try {
            await api.post('/api/connections', {
              name: name.value.trim(), host: host.value.trim(),
              port: Number(port.value) || 445, username: user.value.trim(),
              domain: domain.value.trim(), anonymous: anon.checked,
              password: pass.value,
            });
            closeSheet();
            refresh();
          } catch (err) { toast(err.message); }
        },
      }),
      el('button', { text: 'Cancel', onclick: closeSheet })));
}

async function removeConnection(name) {
  if (!await confirmSheet('Remove connection',
    `Remove ${name}? Mappings that use it are kept, and will fail until it is restored.`,
    'Remove', true)) return;
  try { await api.del(`/api/connections/${encodeURIComponent(name)}`); refresh(); }
  catch (err) {
    if (err.error === 'in_use') {
      if (await confirmSheet('Still in use', err.message + '. Remove anyway?', 'Remove', true)) {
        await api.del(`/api/connections/${encodeURIComponent(name)}?force=1`);
        refresh();
      }
      return;
    }
    toast(err.message);
  }
}

async function showShares(name) {
  const body = el('div', { class: 'browser' }, el('div', { text: 'listing…' }));
  openSheet(el('h3', { text: `Shares on ${name}` }), body,
    el('div', { class: 'row actions' }, el('button', { text: 'Close', onclick: closeSheet })));
  try {
    const r = await api.get(`/api/connections/${encodeURIComponent(name)}/shares`);
    put(body, ...r.shares.map((s) =>
      el('div', { text: `${s.name}${s.comment ? '  — ' + s.comment : ''}` })));
  } catch (err) {
    put(body, el('div', { class: 'bad', text: err.message }));
    handle(err, () => { closeSheet(); showShares(name); });
  }
}

/* --------------------------------------------------------- mapping editor */

function mappingSheet(existing) {
  const m = existing;
  const localRoot = el('input', { type: 'text', value: m ? m.local.root : '' });
  const kind = el('select', {},
    el('option', { value: 'smb', text: 'SMB share' }),
    el('option', { value: 'local', text: 'another local folder' }));
  if (m && m.remote.kind === 'local') kind.value = 'local';

  const conn = el('select', {}, ...state.connections.map((c) =>
    el('option', { value: c.name, text: c.name })));
  if (m && m.remote.connection) conn.value = m.remote.connection;
  const share = el('input', { type: 'text', value: m ? m.remote.share || '' : '' });
  const subpath = el('input', { type: 'text', value: m ? m.remote.subpath || '' : '' });
  const remoteRoot = el('input', { type: 'text', value: m && m.remote.kind === 'local' ? m.remote.root : '' });

  const name = el('input', { type: 'text', value: m ? m.name : '' });
  const casePolicy = el('select', {},
    el('option', { value: 'fold', text: 'fold case (safe for SMB and Windows)' }),
    el('option', { value: 'sensitive', text: 'case sensitive (Linux to Linux only)' }));
  if (m) casePolicy.value = m.case_policy;
  const excludes = el('input', { type: 'text', value: m && m.excludes ? m.excludes.join(', ') : '' });
  const propagate = el('input', { type: 'checkbox' });
  propagate.checked = !!(m && m.propagate_deletes);
  const symlinks = el('input', { type: 'checkbox' });
  symlinks.checked = !!(m && m.follow_symlinks);

  const smbBlock = el('div', {}, field('connection', conn),
    field('share', el('div', { class: 'row' }, share,
      el('button', { text: 'Browse…', onclick: () => browseSMB(conn.value, share, subpath) }))),
    field('subpath within the share', subpath));
  const localBlock = el('div', {}, field('far side folder',
    el('div', { class: 'row' }, remoteRoot,
      el('button', { text: 'Browse…', onclick: () => browseLocal(remoteRoot) }))));

  const save = el('button', { class: 'primary', text: 'Save' });
  // Save is disabled until the server would accept the form, so a blank field
  // says "fill this in" instead of round-tripping to a 400. The check mirrors
  // buildMapping: local_root always; remote_root for a local far side;
  // connection and share for an SMB one.
  const syncSave = () => {
    save.disabled = !localRoot.value.trim() || (kind.value === 'local'
      ? !remoteRoot.value.trim()
      : !conn.value || !share.value.trim());
  };

  const sync = () => {
    smbBlock.classList.toggle('hidden', kind.value !== 'smb');
    localBlock.classList.toggle('hidden', kind.value !== 'local');
    syncSave();
  };
  for (const n of [localRoot, remoteRoot, share]) n.addEventListener('input', syncSave);
  conn.addEventListener('change', syncSave);
  kind.addEventListener('change', sync);
  sync();

  openSheet(
    el('h3', { text: m ? `Edit mapping ${m.id}` : 'Add mapping' }),
    field('name', name),
    field('local folder', el('div', { class: 'row' }, localRoot,
      el('button', { text: 'Browse…', onclick: () => browseLocal(localRoot) }))),
    field('far side', kind),
    smbBlock, localBlock,
    field('case matching', casePolicy),
    field('excludes (comma separated globs)', excludes),
    el('label', { class: 'check' }, propagate,
      'propagate deletions — a file deleted on one side is deleted on the other'),
    el('label', { class: 'check' }, symlinks, 'follow symlinks'),
    el('div', { class: 'row actions' },
      save,
      el('button', { text: 'Cancel', onclick: closeSheet })));

  save.addEventListener('click', async () => {
    const body = {
      name: name.value.trim(),
      local_root: localRoot.value.trim(),
      remote_kind: kind.value,
      remote_root: remoteRoot.value.trim(),
      connection: conn.value || '',
      share: share.value.trim(),
      subpath: subpath.value.trim(),
      case_policy: casePolicy.value,
      excludes: excludes.value.split(',').map((s) => s.trim()).filter(Boolean),
      propagate_deletes: propagate.checked,
      follow_symlinks: symlinks.checked,
      enabled: true,
    };
    try {
      if (m) {
        await api.put(`/api/mappings/${m.id}`, body);
        // The roots, the excludes or the case policy may have moved under it.
        forgetMapping(m.id);
        closeSheet();
        refresh();
      } else {
        // The just-created mapping is selected, and the first Compare
        // runs itself: the walkthrough's third step is the one that runs
        // itself, and a fresh mapping's first act should be to show what
        // is different, not to wait for a button press.
        const saved = await api.post('/api/mappings', body);
        forgetMapping(saved.id);
        goToMapping(saved.id);
        closeSheet();
        await refresh();
        run('diff');
      }
    } catch (err) { toast(err.message); }
  });
}

async function removeMapping(id) {
  if (!await confirmSheet('Remove mapping',
    'The mapping is removed from the config. Its baseline and history stay in the database, ' +
    'so nothing on either disk is touched.', 'Remove', true)) return;
  try { await api.del(`/api/mappings/${id}`); views.delete(id); selected = null; refresh(); }
  catch (err) { toast(err.message); }
}

// browseLocal and browseSMB fill a text field. The field stays editable: a
// picker that cannot reach an unusual mount point must never be the only way in.
async function browseLocal(target) {
  let path = target.value.trim();
  const list = el('div', { class: 'browser' });
  const here = el('p', { class: 'note' });
  const load = async (p) => {
    try {
      const r = await api.get('/api/browse/local' + (p ? `?path=${encodeURIComponent(p)}` : ''));
      path = r.path || '';
      here.textContent = path || 'choose a starting point';
      const items = [];
      if (r.parent) items.push(el('div', { text: '..', onclick: () => load(r.parent) }));
      for (const pl of r.places || []) {
        if (!r.path) items.push(el('div', { text: pl.name, onclick: () => load(pl.path) }));
      }
      for (const e of r.entries || []) items.push(el('div', { text: e.name, onclick: () => load(e.path) }));
      if (r.truncated) items.push(el('div', { class: 'warn', text: '… too many to list' }));
      put(list, ...items);
    } catch (err) { put(list, el('div', { class: 'bad', text: err.message })); }
  };
  openSubSheet(el('h3', { text: 'Choose a folder' }), here, list,
    el('div', { class: 'row actions' },
      el('button', { class: 'primary', text: 'Use this folder',
        onclick: () => { setField(target, path); closeSheet(); } }),
      el('button', { text: 'Cancel', onclick: closeSheet })));
  load(path);
}

async function browseSMB(connection, shareField, subpathField) {
  if (!connection) { toast('choose a connection first'); return; }
  let share = shareField.value.trim();
  let rel = '';
  const list = el('div', { class: 'browser' });
  const here = el('p', { class: 'note' });

  const load = async () => {
    const q = new URLSearchParams({ connection });
    if (share) { q.set('share', share); q.set('path', rel); }
    try {
      const r = await api.get(`/api/browse/smb?${q}`);
      here.textContent = share ? `//${connection}/${share}/${rel}` : `//${connection}`;
      const items = [];
      if (!share) {
        for (const pl of r.places || []) {
          items.push(el('div', { text: pl.name, onclick: () => { share = pl.path; rel = ''; load(); } }));
        }
      } else {
        items.push(el('div', { text: '..', onclick: () => { if (rel) { rel = r.parent; } else { share = ''; } load(); } }));
        for (const e of r.entries || []) items.push(el('div', { text: e.name, onclick: () => { rel = e.path; load(); } }));
        if (r.truncated) items.push(el('div', { class: 'warn', text: '… too many to list' }));
      }
      put(list, ...items);
    } catch (err) {
      put(list, el('div', { class: 'bad', text: err.message }));
      if (err.error === 'password_required') {
        const pw = await askPassword(err.connection);
        if (pw !== null) {
          await api.post(`/api/connections/${encodeURIComponent(err.connection)}/password`, { password: pw });
          closeSheet();
          browseSMB(connection, shareField, subpathField);
        }
      }
    }
  };

  openSubSheet(el('h3', { text: 'Choose a share and folder' }), here, list,
    el('div', { class: 'row actions' },
      el('button', { class: 'primary', text: 'Use this',
        onclick: () => { setField(shareField, share); setField(subpathField, rel); closeSheet(); } }),
      el('button', { text: 'Cancel', onclick: closeSheet })));
  load();
}

/* ---------------------------------------------------------------- history */

async function showJournal(mappingID) {
  const body = el('div', {}, el('p', { class: 'note', text: 'loading…' }));
  openSheet(el('h3', { text: 'History' }), body,
    el('div', { class: 'row actions' }, el('button', { text: 'Close', onclick: closeSheet })));
  try {
    const r = await api.get(`/api/mappings/${mappingID}/journal?limit=200`);
    if (!r.entries.length) { put(body, el('p', { text: 'Nothing recorded yet.' })); return; }
    put(body, el('table', {},
      el('thead', {}, el('tr', {},
        el('th', { text: '#' }), el('th', { text: 'action' }), el('th', { text: 'state' }),
        el('th', { text: 'path' }), el('th', { text: '' }))),
      el('tbody', {}, r.entries.map((e) => el('tr', {},
        el('td', { class: 'num', text: String(e.id) }),
        el('td', {}, actionLabel(e.action)),
        el('td', { class: e.status === 'committed' || e.status === 'trashed' ? 'ok' : 'warn', text: e.status }),
        el('td', { class: 'path', text: e.display_path || e.match_key }),
        el('td', {}, e.status === 'trashed'
          ? el('button', { class: 'link', text: 'restore', onclick: () => undo(e.id, mappingID) })
          : null))))));
  } catch (err) { put(body, el('p', { class: 'bad', text: err.message })); }
}

async function undo(journalID, mappingID) {
  try {
    const e = await api.post('/api/undo', { journal_id: journalID });
    toast(`Restored ${e.display_path || e.match_key} from the trash.`, 'ok');
    showJournal(mappingID);
  } catch (err) { handle(err); }
}

/* ------------------------------------------------------------------- boot */

$('#add-connection').addEventListener('click', () => connectionSheet(null));
$('#add-mapping').addEventListener('click', () => mappingSheet(null));
$('#modal').addEventListener('click', (e) => { if (e.target.id === 'modal') closeSheet(); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') closeSheet(); });

refresh().catch((err) => toast(err.message));
