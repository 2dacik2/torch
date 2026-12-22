'use strict';
const token = location.hash.slice(1);
const $ = id => document.getElementById(id);
const types = {release: 'Релиз', snapshot: 'Снапшот', old_beta: 'Бета', old_alpha: 'Альфа'};
const filters = {release: 'Релизы', snapshot: 'Снапшоты', old: 'Бета и альфа'};
const group = v => v.type.startsWith('old_') ? 'old' : v.type;

let versions = [], latest = {}, demoSince = 0;
let state = {installed: [], settings: {}}, installed = new Set();
let selected = null, filter = 'release', shownError = 0, listKey = '', detailKey = '', accountKey = '';

function el(tag, props = {}, ...kids) {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...kids.filter(k => k != null));
  return e;
}
const button = (text, cls, onclick, disabled = false) => el('button', {type: 'button', textContent: text, className: cls, onclick, disabled});

async function api(path, body) {
  const r = await fetch('/api/' + path, {
    method: body ? 'POST' : 'GET', headers: {'X-Torch': token}, body: body && JSON.stringify(body),
  });
  if (!r.ok) throw new Error('Лаунчер не отвечает');
  return r.json();
}
async function act(name, body = {}) {
  try {
    const r = await api('do/' + name, body);
    if (r.error) toast(r.error);
    await poll();
    return !r.error;
  } catch (e) { toast(e.message); return false; }
}
function toast(text) {
  $('toast').firstElementChild.textContent = text[0].toUpperCase() + text.slice(1);
  $('toast').hidden = false;
}

const date = v => new Date(v.releaseTime).toLocaleDateString('ru-RU', {day: 'numeric', month: 'long', year: 'numeric'});
const mb = n => (n / 1048576).toLocaleString('ru-RU', {maximumFractionDigits: 0});

function duration(seconds) {
  const m = Math.floor(seconds / 60), h = Math.floor(m / 60);
  return !m ? 'меньше минуты' : !h ? `${m} мин` : m % 60 ? `${h} ч ${m % 60} мин` : `${h} ч`;
}
const lastDay = p => new Date(p.last).toLocaleDateString('ru-RU', {day: 'numeric', month: 'long'});
let playedKey = '';
function renderPlayed() {
  const all = Object.entries(state.played).filter(([, p]) => p.seconds > 0).sort((a, b) => b[1].seconds - a[1].seconds);
  const key = JSON.stringify(all.map(([id, p]) => [id, duration(p.seconds), lastDay(p)]));
  if (key === playedKey) return;
  playedKey = key;
  const total = all.reduce((n, [, p]) => n + p.seconds, 0);
  $('playedBtn').hidden = !all.length;
  $('playedBtn').textContent = `Всего в игре: ${duration(total)}`;
  $('playedList').replaceChildren(...all.map(([id, p]) => {
    const fill = el('div');
    fill.style.width = p.seconds / all[0][1].seconds * 100 + '%';
    return el('li', {}, el('div', {}, el('b', {textContent: id}), el('span', {textContent: duration(p.seconds)})),
      el('div', {className: 'bar'}, fill), el('small', {textContent: `Последний раз ${lastDay(p)}`}));
  }));
}

function renderFilters() {
  $('filters').replaceChildren(...Object.entries(filters).map(([k, name]) => {
    const b = button(name, '', () => { filter = k; renderFilters(); renderList(); });
    b.setAttribute('aria-pressed', k === filter);
    return b;
  }));
}

function versionItem(v, withType) {
  const b = button('', '', () => select(v.id));
  b.dataset.id = v.id;
  b.append(el('b', {textContent: v.id}), el('i', {textContent: installed.has(v.id) ? 'Установлена' : ''}),
    el('small', {textContent: (withType ? types[v.type] + ', ' : '') + date(v)}));
  return el('li', {}, b);
}
function select(id) { selected = id; markSelected(); renderDetail(); }

function renderList() {
  const q = $('search').value.trim().toLowerCase();
  const items = [];
  if (q) {
    // A search looks through every type, exact and leading matches first.
    const rank = v => { const id = v.id.toLowerCase(); return id === q ? 0 : id.startsWith(q) ? 1 : 2; };
    items.push(...versions.filter(v => v.id.toLowerCase().includes(q)).sort((a, b) => rank(a) - rank(b)).map(v => versionItem(v, true)));
  } else {
    const mine = versions.filter(v => installed.has(v.id));
    if (mine.length) items.push(el('li', {}, el('h3', {textContent: 'Установленные'})), ...mine.map(v => versionItem(v, true)));
    const rest = versions.filter(v => group(v) === filter && !installed.has(v.id));
    if (mine.length && rest.length) items.push(el('li', {}, el('h3', {textContent: 'Можно установить'})));
    items.push(...rest.map(v => versionItem(v, filter === 'old')));
  }
  if (!items.length) {
    items.push(el('li', {className: 'empty', textContent: state.listError || (versions.length ? 'Ничего не нашлось' : 'Загружаю список…')}));
    if (state.listError) items.push(el('li', {}, button('Повторить', 'ghost', () => act('refresh'))));
  }
  $('list').replaceChildren(...items);
  markSelected();
}
function markSelected() {
  for (const b of $('list').querySelectorAll('button[data-id]')) b.setAttribute('aria-current', b.dataset.id === selected);
}

function renderDetail() {
  const v = versions.find(v => v.id === selected), job = state.job, box = $('detail');
  if (!v) { box.replaceChildren(); detailKey = ''; return; }
  const mine = job && (!job.id || job.id === v.id); // no id: moving files, shown everywhere
  const key = JSON.stringify([v.id, installed.has(v.id), state.running, job && [job.id, job.stage], state.account]);
  if (key !== detailKey) {
    detailKey = key;
    const has = installed.has(v.id), running = state.running === v.id;
    const demo = !state.account, noDemo = demo && new Date(v.releaseTime) < demoSince;
    const tag = v.id === latest.release ? ', самая новая' : v.id === latest.snapshot ? ', самый новый снапшот' : '';
    const kids = [el('h2', {textContent: v.id}), el('p', {className: 'meta'}, `${types[v.type] || v.type} от ${date(v)}${tag}`, el('span', {id: 'playedHere'}))];
    if (mine) {
      kids.push(el('div', {},
        el('div', {className: 'stage'}, el('span', {textContent: job.stage}), el('span', {id: 'amount'})),
        el('div', {className: 'bar'}, el('div', {id: 'fill'})),
        el('div', {className: 'row more'}, button('Отменить', 'ghost', () => act('cancel')))));
    } else {
      // One button both installs and starts the game.
      const busy = !!job || !!state.running;
      const go = running ? button('Закрыть игру', 'ghost go', () => act('stop'))
        : noDemo ? button('Войти и играть', 'primary go', openAccount)
        : button(demo ? 'Играть в демо' : 'Играть', 'primary go', () => act('play', {id: v.id}), busy);
      kids.push(el('div', {className: 'row'}, go,
        button('Через официальный лаунчер', 'ghost', () => act('official', {id: v.id}))));
      if (!has) kids.push(el('div', {className: 'row more'}, button('Только установить', 'ghost', () => act('install', {id: v.id}), !!job)));
      if (has) kids.push(el('div', {className: 'row more'},
        button('Открыть папку', 'ghost', () => act('folder', {id: v.id})),
        button('Проверить файлы', 'ghost', () => act('repair', {id: v.id}), !!job || running),
        button('Удалить', 'ghost', () => askDelete(v.id), running)));
      if (demo && !running) kids.push(el('p', {className: 'note', textContent: noDemo
        ? 'У этой версии нет демо-режима: нужен вход в аккаунт или официальный лаунчер.'
        : 'Без входа доступно только демо. Полная игра: после входа или через официальный лаунчер.'}));
      if (job) kids.push(el('p', {className: 'note', textContent: `Сейчас устанавливается ${job.id}.`}));
    }
    box.replaceChildren(...kids);
  }
  if (ramBuilt) showMemory();
  const p = state.played[v.id];
  if ($('playedHere')) $('playedHere').textContent = p?.seconds ? `Вы играли ${duration(p.seconds)}, последний раз ${lastDay(p)}` : '';
  if (mine) {
    $('fill').style.width = job.total ? Math.min(100, job.done / job.total * 100) + '%' : '0';
    $('amount').textContent = job.total ? `${mb(job.done)} из ${mb(job.total)} МБ` : '';
  }
}

function askDelete(id) {
  $('delName').textContent = id;
  $('confirm').returnValue = '';
  $('confirm').onclose = () => { if ($('confirm').returnValue === 'yes') act('delete', {id}); };
  $('confirm').showModal();
}

function openAccount() { accountKey = ''; renderAccount(); $('account').showModal(); }
function renderAccount() {
  $('accountBtn').textContent = state.account || 'Войти';
  const key = JSON.stringify([state.account, state.login, state.settings.clientId]);
  if (key === accountKey) return;
  accountKey = key;
  const close = button('Закрыть', 'ghost', () => $('account').close());
  const kids = [el('h2', {textContent: 'Аккаунт'})];
  if (state.account) {
    kids.push(el('p', {textContent: `Вы вошли как ${state.account}.`}),
      el('div', {className: 'row'}, button('Выйти', 'ghost', () => act('logout')), close));
  } else if (state.login) {
    kids.push(el('p', {textContent: 'Откройте страницу Microsoft и введите там этот код:'}),
      el('div', {className: 'code', textContent: state.login.code}),
      el('div', {className: 'row'}, button('Открыть страницу', 'primary', () => act('login-open')),
        button('Отменить', 'ghost', () => act('login-cancel'))));
  } else if (!state.settings.clientId) {
    kids.push(el('p', {textContent: 'Чтобы входить прямо здесь, лаунчеру нужен Client ID, одобренный Mojang. Пока его нет, полная игра запускается кнопкой «Играть через официальный лаунчер».'}),
      el('div', {className: 'row'}, button('Указать Client ID', 'primary', () => { $('account').close(); openSettings(); }), close));
  } else {
    kids.push(el('p', {textContent: 'Войдите в аккаунт Microsoft, на котором куплена Minecraft: Java Edition.'}),
      el('div', {className: 'row'}, button('Войти через Microsoft', 'primary', () => act('login')), close));
  }
  $('accountBody').replaceChildren(...kids);
}

const gb = m => (m / 1024).toLocaleString('ru-RU') + ' ГБ';
let ramBuilt = false, memTimer = 0;

function buildRam() {
  ramBuilt = true;
  $('mem').max = state.maxMemory;
  $('mem').value = state.settings.memoryMB;
  $('presets').replaceChildren(...[2, 3, 4, 6, 8, 12, 16].map(g => g * 1024).filter(m => m <= state.maxMemory).map(m => {
    const b = button(gb(m), '', () => { $('mem').value = m; changeMemory(); });
    b.dataset.mb = m;
    return b;
  }));
  $('ram').hidden = false;
}
function showMemory() {
  const m = +$('mem').value, v = versions.find(v => v.id === selected);
  $('memOut').textContent = gb(m);
  for (const b of $('presets').children) b.setAttribute('aria-pressed', +b.dataset.mb === m);
  // 1.18 made worlds taller and raised what the game needs.
  const enough = v && new Date(v.releaseTime) >= new Date('2021-11-30') ? 4096 : 2048;
  const total = state.totalMemory, low = m < enough, high = m > total * 0.75;
  $('memHint').classList.toggle('warn', low || high);
  $('memHint').textContent = high ? 'Для Windows и других программ останется мало памяти, игра может тормозить.'
    : low ? `Для ${v.id} лучше выделить ${gb(enough)}, если памяти хватает.`
    : `Всего на компьютере ${gb(Math.round(total / 1024) * 1024)}. Без модов для ${v ? v.id : 'игры'} обычно хватает ${gb(enough)}.`;
}
function changeMemory() {
  showMemory();
  clearTimeout(memTimer);
  memTimer = setTimeout(() => act('settings', {memoryMB: +$('mem').value, clientId: state.settings.clientId}), 250);
}

function openSettings() {
  $('clientId').value = state.settings.clientId;
  $('dataDir').value = state.root;
  $('moveData').checked = true;
  checked = '';
  settingsError('');
  showUpdate();
  showDir();
  $('settings').showModal();
}
function settingsError(text) {
  $('settingsError').textContent = text && text[0].toUpperCase() + text.slice(1);
  $('settingsError').hidden = !text;
}
function showDir() {
  const path = $('dataDir').value.trim();
  $('dirMore').hidden = path === state.root || !state.hasData;
  $('defaultDir').hidden = path === state.defaultRoot;
}
function showUpdate() {
  const u = state.update;
  $('update').hidden = !u;
  $('checkUpdate').hidden = !!u;
  if (!checking) $('about').textContent = u ? `Torch ${state.version}, готово обновление ${u.version}` : checked || `Torch ${state.version}`;
  if (!u) return;
  $('update').querySelector('b').textContent = `Torch обновлён до ${u.version}`;
  $('update').querySelector('span').textContent = u.notes || 'Новая версия откроется после перезапуска.';
  $('restart').disabled = !!state.job || !!state.running;
}
let checking = false, checked = '';
let shownCrash = 0;
function showCrash() {
  const c = state.crash;
  if (!c || c.seq === shownCrash) return;
  shownCrash = c.seq;
  const again = () => act('play', {id: c.id});
  const [label, run] = {
    memory: [`Поставить ${gb(c.memory || 0)} и играть`, async () => {
      if (!await act('settings', {memoryMB: c.memory, clientId: state.settings.clientId})) return;
      $('mem').value = state.settings.memoryMB;
      showMemory();
      again();
    }],
    repair: ['Исправить и играть', () => act('repair-play', {id: c.id})],
    driver: ['Как обновить драйвер', () => act('driver')],
    folder: ['Открыть папку версии', () => act('folder', {id: c.id})],
    settings: ['Открыть настройки', openSettings],
    retry: ['Попробовать ещё раз', again],
  }[c.action];
  $('crashTitle').textContent = c.title;
  $('crashWhy').textContent = c.why;
  $('crashFix').textContent = c.fix;
  $('crashDetail').textContent = c.detail;
  $('crashMore').hidden = !c.detail;
  $('crashMore').open = false;
  $('crashAct').textContent = label;
  $('crashAct').onclick = () => { $('crash').close(); select(c.id); run(); };
  for (const d of document.querySelectorAll('dialog[open]')) d.close();
  $('crash').showModal();
}

// Themes: name and the colour of buttons when no own one is chosen.
const themes = {coal: ['Уголь', '#ff9a2e'], light: ['Светлая', '#e07a10'], forest: ['Лес', '#6fc45a'], nether: ['Незер', '#ff6a45'], end: ['Край', '#b88cff']};
const accents = {'#ff9a2e': 'Факел', '#f2c94c': 'Золото', '#6fc45a': 'Изумруд', '#4cc3e0': 'Алмаз', '#5b8def': 'Лазурит', '#b88cff': 'Аметист', '#ef5b5b': 'Редстоун'};
let look = null, lookTimer = 0, pictureShown = 0;

const rgb = hex => [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16));
const light = c => { const [r, g, b] = c.map(v => (v /= 255) <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4); return .2126 * r + .7152 * g + .0722 * b; };
const contrast = (a, b) => { const [x, y] = [light(a), light(b)].sort((p, q) => q - p); return (x + .05) / (y + .05); };
const mix = (a, b, k) => a.map((v, i) => v + (b[i] - v) * k);

function applyLook() {
  const root = document.documentElement, css = root.style;
  root.dataset.theme = look.theme;
  const accent = rgb(look.accent || themes[look.theme][1]);
  const of = name => rgb(getComputedStyle(root).getPropertyValue(name).trim().replace(/^#(.)(.)(.)$/, '#$1$1$2$2$3$3'));
  const side = of('--side'), text = of('--text'), dark = [20, 14, 8], white = [255, 255, 255];
  const str = c => `rgb(${c.map(Math.round).join(' ')})`;
  css.setProperty('--accent', str(accent));
  css.setProperty('--ink', str(contrast(accent, dark) >= contrast(accent, white) ? dark : white));
  // Any colour can be picked, so as text it moves towards the text colour until it reads well.
  const until = (on, least) => {
    for (let k = 0; k < 1; k += .1) if (contrast(mix(accent, text, k), on) >= least) return mix(accent, text, k);
    return text;
  };
  const mark = until(side, 2.5); // edges, sliders and the selected value
  css.setProperty('--mark', str(mark));
  css.setProperty('--accent-text', str(until(mix(side, mark, .16), 5)));
  css.setProperty('--veil', `color-mix(in srgb,var(--bg) ${look.dim}%,transparent)`);
}
function changeLook(change) {
  Object.assign(look, change);
  applyLook();
  renderLook();
  clearTimeout(lookTimer);
  lookTimer = setTimeout(async () => {
    const r = await api('do/look', {look}).catch(e => ({error: e.message}));
    lookError(r.error);
  }, 200);
}
function lookError(text) { $('lookError').textContent = text ? text[0].toUpperCase() + text.slice(1) : ''; $('lookError').hidden = !text; }
function buildLook() {
  $('themes').replaceChildren(...Object.entries(themes).map(([id, [name, own]]) => {
    const b = button('', '', () => changeLook({theme: id}));
    b.dataset.theme = id;
    b.style.setProperty('--own', own);
    b.append(el('i'), name);
    return b;
  }));
  const custom = el('input', {type: 'color', id: 'custom', oninput: e => changeLook({accent: e.target.value})});
  $('accents').replaceChildren(...Object.entries(accents).map(([c, name]) => {
    const b = button('', '', () => changeLook({accent: c}));
    b.style.setProperty('--own', c);
    b.title = name;
    b.setAttribute('aria-label', name);
    b.dataset.accent = c;
    return b;
  }), el('label', {}, custom, 'Свой'));
}
function renderLook() {
  const now = look.accent || themes[look.theme][1];
  for (const b of $('themes').children) b.setAttribute('aria-pressed', b.dataset.theme === look.theme);
  for (const b of $('accents').querySelectorAll('button')) b.setAttribute('aria-pressed', b.dataset.accent === now);
  $('custom').value = now;
  $('dim').value = look.dim;
  $('dimOut').textContent = look.dim + '%';
  $('dimRow').hidden = $('removePicture').hidden = !pictureShown;
}
async function showPicture() {
  if (state.picture === pictureShown) return;
  pictureShown = state.picture;
  const root = document.documentElement, old = root.dataset.picture;
  if (pictureShown) {
    const r = await fetch('/api/picture', {headers: {'X-Torch': token}});
    const url = URL.createObjectURL(await r.blob());
    root.style.setProperty('--picture', `url(${url})`);
    root.dataset.picture = url;
  } else {
    root.style.removeProperty('--picture');
    delete root.dataset.picture;
  }
  root.classList.toggle('picture', !!pictureShown);
  if (old) URL.revokeObjectURL(old);
  renderLook();
}
async function sendPicture(f) {
  if (!f) return;
  try {
    const r = await fetch('/api/picture', {method: 'POST', headers: {'X-Torch': token}, body: f});
    lookError((await r.json()).error);
    await poll();
  } catch { lookError('не получилось загрузить картинку'); }
}
async function resetLook() {
  changeLook({theme: 'coal', accent: '', dim: 40});
  await act('picture-remove');
}

async function checkUpdate() {
  checking = true;
  $('checkUpdate').disabled = true;
  $('about').textContent = 'Проверяю…';
  try {
    const r = await api('do/update-check', {});
    settingsError(r.error || '');
    checked = r.error ? '' : `Torch ${state.version}, это последняя версия`;
  } catch (e) { settingsError(e.message); }
  checking = false;
  $('checkUpdate').disabled = false;
  showUpdate();
}
async function restart() {
  try {
    const r = await api('do/restart', {});
    if (r.error) toast(r.error); else stopped = true;
  } catch (e) { toast(e.message); }
}
async function pickDir() {
  $('pickDir').disabled = true;
  try {
    const r = await api('pick-folder', {});
    settingsError(r.error || '');
    if (r.path) $('dataDir').value = r.path;
    showDir();
  } catch (e) { settingsError(e.message); }
  $('pickDir').disabled = false;
}
async function saveSettings() {
  try {
    let r = await api('do/settings', {memoryMB: +$('mem').value, clientId: $('clientId').value});
    if (!r.error && $('dataDir').value.trim() !== state.root)
      r = await api('do/data-dir', {path: $('dataDir').value, move: state.hasData && $('moveData').checked});
    settingsError(r.error || '');
    if (r.error) return;
    $('settings').close();
    await poll();
  } catch (e) { settingsError(e.message); }
}

async function poll() {
  state = await api('state');
  installed = new Set(state.installed);
  if (!look) { look = state.settings.look; buildLook(); applyLook(); renderLook(); }
  await showPicture();
  if (state.loaded && !versions.length) {
    const r = await api('versions');
    versions = r.manifest.versions;
    latest = r.manifest.latest;
    demoSince = new Date(r.demoSince);
    selected ??= versions.some(v => v.id === state.settings.last) ? state.settings.last : latest.release;
  }
  if (state.errorSeq > shownError) { shownError = state.errorSeq; toast(state.error); }
  $('offline').hidden = !state.offline || !versions.length;
  const key = JSON.stringify([state.installed, versions.length, state.listError]);
  if (key !== listKey) { listKey = key; renderList(); }
  if (!ramBuilt && versions.length) buildRam();
  renderDetail();
  renderAccount();
  renderPlayed();
  showUpdate();
  if (versions.length) showCrash();
}
let stopped = false;
async function loop() {
  if (stopped) return;
  try { await poll(); } catch { if (!stopped) toast('Лаунчер не отвечает. Перезапустите его.'); }
  setTimeout(loop, 500);
}

$('search').oninput = renderList;
$('mem').oninput = changeMemory;
$('saveSettings').onclick = saveSettings;
$('settings').querySelector('form').onsubmit = e => { if (e.submitter?.id !== 'saveSettings' && document.activeElement.type === 'text') { e.preventDefault(); saveSettings(); } };
$('playedBtn').onclick = () => $('played').showModal();
$('playedClose').onclick = () => $('played').close();
$('gameFolder').onclick = () => act('game-folder');
$('crashClose').onclick = () => $('crash').close();
$('crashReport').onclick = () => act('report');
$('lookBtn').onclick = () => { lookError(''); $('look').showModal(); };
$('closeLook').onclick = () => $('look').close();
$('resetLook').onclick = resetLook;
$('pickPicture').onclick = () => $('picture').click();
$('picture').onchange = e => { sendPicture(e.target.files[0]); e.target.value = ''; };
$('removePicture').onclick = () => act('picture-remove');
$('dim').oninput = e => changeLook({dim: +e.target.value});
$('checkUpdate').onclick = checkUpdate;
$('restart').onclick = restart;
$('dataDir').oninput = showDir;
$('pickDir').onclick = pickDir;
$('defaultDir').onclick = () => { $('dataDir').value = state.defaultRoot; showDir(); };
$('settingsBtn').onclick = openSettings;
$('accountBtn').onclick = openAccount;
$('toastClose').onclick = () => { $('toast').hidden = true; };
renderFilters();
loop();
