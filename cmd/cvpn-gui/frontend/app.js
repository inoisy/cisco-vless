'use strict';

const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const EXIT_NAMES = { vless: 'VLESS', wg: 'WireGuard', awg: 'AmneziaWG' };

async function api(method, path, body) {
  const r = await fetch('/api' + path, {
    method,
    headers: body ? { 'Content-Type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.error || r.statusText);
  return data;
}

function flash(text, isError) {
  const el = $('#flash');
  el.textContent = text;
  el.className = 'flash' + (isError ? ' error' : '');
  el.hidden = !text;
  clearTimeout(flash.t);
  if (text && !isError) flash.t = setTimeout(() => (el.hidden = true), 5000);
}

// busy: кнопка неактивна, пока идёт запрос; результат — во flash.
async function busy(btn, fn) {
  btn.classList.add('busy');
  try {
    const res = await fn();
    if (res && res.message) flash(res.message);
    return res;
  } catch (e) {
    flash(e.message, true);
  } finally {
    btn.classList.remove('busy');
    refresh();
  }
}

// --- вкладки ---------------------------------------------------------------

function showTab(name) {
  const tab = name === 'connect' ? 'status' : name;
  $$('.tabs button').forEach(b => b.classList.toggle('active', b.dataset.tab === tab));
  $$('.tab').forEach(t => t.classList.toggle('active', t.id === 'tab-' + tab));
  if (tab === 'settings') loadSettings();
  if (tab === 'logs') loadLogs();
  if (name === 'connect') setTimeout(() => $('#otp').focus(), 50);
}
window.cvpnShow = showTab; // зовёт трей
// Трей: cisco отвалилась сама — просим новый код.
window.cvpnDropped = () => {
  showTab('connect');
  flash('Cisco отключилась (сервер выкинул сессию) — введи новый код и нажми Enter', true);
};
$$('.tabs button').forEach(b => b.addEventListener('click', () => showTab(b.dataset.tab)));
document.addEventListener('click', e => {
  const g = e.target.closest('[data-goto]');
  if (g) { e.preventDefault(); showTab(g.dataset.goto); }
});

// --- статус ----------------------------------------------------------------

let status = null;

async function refresh(withIP) {
  try {
    status = await api('GET', '/status' + (withIP ? '?ip=1' : ''));
    $('#daemon-down').hidden = true;
  } catch (e) {
    status = null;
    $('#daemon-down').hidden = false;
  }
  render(withIP);
  renderServers();
}

// Серверы VLESS с задержкой — только при включённом vless.
async function renderServers() {
  const box = $('#servers');
  let r = null;
  if (status && status.exit === 'vless') r = await api('GET', '/servers').catch(() => null);
  box.hidden = !r || !r.running || !r.servers.length;
  box.replaceChildren();
  if (box.hidden) return;
  for (const [title, list] of [['Свои серверы', r.servers.filter(x => !x.reserve)], ['Резерв', r.servers.filter(x => x.reserve)]]) {
    if (!list.length) continue;
    const h = document.createElement('h3');
    h.textContent = title;
    const ul = document.createElement('ul');
    for (const x of list) {
      const li = document.createElement('li');
      li.classList.toggle('active', !!x.active);
      const name = document.createElement('span');
      name.textContent = x.name;
      name.title = x.host;
      const state = document.createElement('span');
      state.className = x.delay ? 'muted' : 'dead';
      state.textContent = (x.active ? 'сейчас · ' : '') + (x.delay ? x.delay + ' мс' : 'не отвечает');
      li.append(name, state);
      ul.append(li);
    }
    box.append(h, ul);
  }
}

function render(withIP) {
  const s = status;
  const down = !s;
  $$('#tab-status button').forEach(b => (b.disabled = down));

  const pill = (el, on, text) => { el.textContent = text; el.classList.toggle('on', on); };
  pill($('#cisco-pill'), !!(s && s.cisco), s ? (s.cisco ? 'подключён' : 'выключен') : '—');
  pill($('#exit-pill'), !!(s && s.exit), s ? (s.exit ? EXIT_NAMES[s.exit] + (s.on_reserve ? ' · резерв' : '') : 'напрямую') : '—');

  $('#cisco-off-ctl').hidden = !s || s.cisco || !s.configured;
  $('#cisco-on-ctl').hidden = !s || !s.cisco;
  $('#cisco-unconf').hidden = !s || s.configured;
  if (s && s.cisco && s.corp_host) {
    $('#corp').textContent = `${s.corp_host} → ${s.corp_ip || 'НЕ РЕЗОЛВИТСЯ'}`;
  } else {
    $('#corp').textContent = '';
  }

  $$('#exits button').forEach(b => {
    const e = b.dataset.exit;
    b.classList.toggle('active', !!s && s.exit === e);
    b.disabled = down || (e !== '' && !s.exits.includes(e));
    b.title = b.disabled && !down ? 'не настроен — см. Настройки' : '';
  });

  $('#all-on').disabled = down || !s.configured;
  $('#all-off').disabled = down || (!s.cisco && !s.exit);
  if (withIP && s) $('#ip').textContent = s.ip || 'нет ответа';

  $('#warnings').innerHTML = '';
  (s && s.warnings || []).forEach(w => {
    const li = document.createElement('li');
    li.textContent = w;
    $('#warnings').append(li);
  });
}

$('#cisco-on').addEventListener('click', e =>
  busy(e.target, () => api('POST', '/cisco/on', { otp: $('#otp').value.trim() })).then(() => ($('#otp').value = '')));
$('#otp').addEventListener('keydown', e => { if (e.key === 'Enter') $('#cisco-on').click(); });
$('#cisco-off').addEventListener('click', e => busy(e.target, () => api('POST', '/cisco/off')));
$$('#exits button').forEach(b => b.addEventListener('click', () => {
  const e = b.dataset.exit;
  busy(b, () => api('POST', e ? `/exit/${e}/on` : '/exit/off')).then(() => refresh(true));
}));
$('#all-on').addEventListener('click', e => {
  const exit = status && status.exits.includes('vless') ? 'vless' : (status && status.exits[0]) || '';
  busy(e.target, () => api('POST', '/on', { exit, otp: $('#otp').value.trim() }))
    .then(() => { $('#otp').value = ''; refresh(true); });
});
$('#all-off').addEventListener('click', e => busy(e.target, () => api('POST', '/off')).then(() => refresh(true)));
$('#ip-refresh').addEventListener('click', () => { $('#ip').textContent = '…'; refresh(true); });

// --- настройки -------------------------------------------------------------

const form = $('#settings');
let settings = null;

// Источники vless: в настройке службы — одной строкой, «свои | резерв».
const sources = { main: [], reserve: [] };

function setSources(spec) {
  const words = spec.split(/\s+/).filter(Boolean);
  const i = words.indexOf('|');
  sources.main = i < 0 ? words : words.slice(0, i);
  sources.reserve = i < 0 ? [] : words.slice(i + 1);
  $$('.sources input').forEach(x => (x.value = ''));
  renderSources();
}

function sourcesSpec() {
  const { main, reserve } = sources;
  return (reserve.length ? [...main, '|', ...reserve] : main).join(' ');
}

// В ссылке ключ, в подписке токен: показываем имя и хост, целиком — по щелчку.
function sourceName(src) {
  let host = '';
  try { host = new URL(src.replace(/^[a-z0-9]+:/i, 'https:')).hostname; } catch { /* не URL */ }
  if (src.startsWith('https://')) return ['Подписка ' + host, ''];
  let name = src.split('#')[1] || '';
  try { name = decodeURIComponent(name); } catch { /* как есть */ }
  return [name || host, name ? host : ''];
}

function renderSources() {
  for (const box of $$('.sources')) {
    const group = box.dataset.group;
    const other = group === 'main' ? 'reserve' : 'main';
    $('ul', box).replaceChildren(...sources[group].map((src, i) => {
      const li = document.createElement('li');
      const text = document.createElement('span');
      const [name, host] = sourceName(src);
      const b = document.createElement('b');
      b.textContent = name;
      const small = document.createElement('small');
      small.className = 'muted';
      small.textContent = host;
      text.append(b, ' ', small);
      text.title = 'Щёлкни — показать целиком';
      text.className = 'src';
      text.addEventListener('click', () => {
        const open = li.querySelector('code');
        if (open) return open.remove();
        const code = document.createElement('code');
        code.textContent = src;
        li.append(code);
      });
      const btn = (label, fn) => {
        const x = document.createElement('button');
        x.type = 'button';
        x.textContent = label;
        x.addEventListener('click', () => { fn(); renderSources(); });
        return x;
      };
      li.append(text,
        btn(group === 'main' ? 'в резерв' : 'в свои', () => sources[other].push(...sources[group].splice(i, 1))),
        btn('удалить', () => sources[group].splice(i, 1)));
      return li;
    }));
  }
}

function addSource(box) {
  const inp = $('input', box);
  const words = inp.value.split(/\s+/).filter(Boolean);
  const bad = words.find(w => !/^(vless|hysteria2|hy2|https):\/\//.test(w));
  if (bad) {
    flash('Нужна ссылка vless://, hysteria2:// или подписка https://', true);
    return false;
  }
  const known = new Set([...sources.main, ...sources.reserve]);
  sources[box.dataset.group].push(...new Set(words.filter(w => !known.has(w))));
  inp.value = '';
  renderSources();
  return true;
}
$$('.sources').forEach(box => {
  $('[data-add]', box).addEventListener('click', () => addSource(box));
  $('input', box).addEventListener('keydown', e => {
    if (e.key === 'Enter') { e.preventDefault(); addSource(box); }
  });
});

async function loadSettings() {
  try {
    settings = await api('GET', '/settings');
  } catch (e) {
    flash(e.message, true);
    return;
  }
  for (const el of form.elements) {
    if (!el.name || el.type === 'file' || el.type === 'checkbox') continue;
    const v = settings[el.name];
    el.value = Array.isArray(v) ? v.join(' ') : (v ?? '');
  }
  setSources(settings.vless_link || '');
  form.ru_direct.checked = !!(settings.routing && settings.routing.ru_direct);
  form.proxy_domains.value = ((settings.routing && settings.routing.proxy_domains) || []).join(' ');
  form.wg_conf.value = form.awg_conf.value = '';
  form.wg_del.checked = form.awg_del.checked = false;
  $('#wg-state').textContent = settings.has_wg ? '— загружен' : '— нет';
  $('#awg-state').textContent = settings.has_awg ? '— загружен' : '— нет';
  $('#probe-confirm').hidden = true;
  loadPasswordState();
}

async function loadPasswordState() {
  try {
    const r = await api('GET', '/password');
    $('#password-state').textContent = r.has ? 'сохранён' : 'не сохранён';
  } catch {
    $('#password-state').textContent = '';
  }
}

form.addEventListener('submit', async e => {
  e.preventDefault();
  if (!$$('.sources').every(addSource)) return; // вставили, но не нажали «Добавить»
  const f = form;
  const body = {
    cisco_host: f.cisco_host.value.trim(),
    cisco_user: f.cisco_user.value.trim(),
    cisco_group: f.cisco_group.value.trim(),
    cisco_pin: f.cisco_pin.value.trim(),
    corp_domains: f.corp_domains.value.split(/[\s,]+/).filter(Boolean),
    corp_check_host: f.corp_check_host.value.trim(),
    vless_link: sourcesSpec(),
    routing: {
      ru_direct: f.ru_direct.checked,
      proxy_domains: f.proxy_domains.value.split(/[\s,]+/).filter(Boolean),
    },
    boot_exit: f.boot_exit.value,
    openconnect: f.openconnect.value.trim(),
    vpnc_script: f.vpnc_script.value.trim(),
    sing_box: f.sing_box.value.trim(),
  };
  for (const k of ['wg', 'awg']) {
    if (f[k + '_del'].checked) body[k + '_conf'] = '';
    else if (f[k + '_conf'].value.trim()) body[k + '_conf'] = f[k + '_conf'].value;
  }
  if (body.cisco_host && !body.cisco_pin) {
    flash('Получи и подтверди сертификат сервера Cisco', true);
    return;
  }
  await busy(e.submitter || $('button[type=submit]', form), async () => {
    const r = await api('PUT', '/settings', body);
    await loadSettings();
    const warn = (r && r.warnings) || [];
    return { message: ['Настройки сохранены', ...warn].join('\n') };
  });
});

$('#probe').addEventListener('click', e => busy(e.target, async () => {
  const host = form.cisco_host.value.trim();
  if (!host) throw new Error('Сначала укажи сервер');
  const r = await api('POST', '/probe', { host });
  if (r.pin === form.cisco_pin.value) return { message: 'Сертификат не изменился' };
  $('#probe-pin').textContent = r.pin;
  $('#probe-ip').textContent = r.ip;
  $('#probe-confirm').hidden = false;
}));
$('#probe-ok').addEventListener('click', () => {
  form.cisco_pin.value = $('#probe-pin').textContent;
  $('#probe-confirm').hidden = true;
  flash('Сертификат принят — не забудь «Сохранить»');
});
$('#probe-no').addEventListener('click', () => ($('#probe-confirm').hidden = true));

$('#password-save').addEventListener('click', e => {
  const pw = $('#password').value;
  if (!pw) return flash('Пустой пароль', true);
  if (!settings || !settings.cisco_user) return flash('Сначала сохрани логин', true);
  busy(e.target, () => api('POST', '/password', { password: pw }))
    .then(() => { $('#password').value = ''; loadPasswordState(); });
});

$$('input[type=file][data-into]').forEach(inp => inp.addEventListener('change', async () => {
  const file = inp.files[0];
  if (file) form[inp.dataset.into].value = await file.text();
  inp.value = '';
}));

// --- логи ------------------------------------------------------------------

async function loadLogs() {
  try {
    const l = await api('GET', '/logs');
    $('#log-cisco').textContent = l.cisco || '—';
    $('#log-vless').textContent = l.vless || '—';
    $('#log-daemon').textContent = l.daemon || '—';
    $$('#tab-logs pre').forEach(p => (p.scrollTop = p.scrollHeight));
  } catch (e) {
    flash(e.message, true);
  }
}
$('#logs-refresh').addEventListener('click', loadLogs);

// --- старт -----------------------------------------------------------------

refresh(true);
setInterval(() => { if (!document.hidden) refresh(); }, 3000);
document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(true); });
