/* Focus Timer frontend: no build step, server-authoritative countdown. */

const $ = (id) => document.getElementById(id);

const els = {
  userEmail: $('user-email'),
  installBtn: $('install-btn'),
  pushBtn: $('push-btn'),
  logoutBtn: $('logout-btn'),
  idle: $('idle-view'),
  active: $('active-view'),
  ended: $('ended-view'),
  install: $('install-guidance'),
  installText: $('install-text'),
  disconnected: $('disconnected-banner'),
  taskSearch: $('task-search'),
  taskSearchBtn: $('task-search-btn'),
  taskList: $('task-list'),
  taskEmpty: $('task-empty'),
  manualTitle: $('manual-title'),
  duration: $('duration'),
  note: $('note'),
  startBtn: $('start-btn'),
  startError: $('start-error'),
  activeTitle: $('active-title'),
  activeNote: $('active-note'),
  activeMeta: $('active-meta'),
  clock: $('clock'),
  extendBtn: $('extend-btn'),
  abandonBtn: $('abandon-btn'),
  actionError: $('action-error'),
  endedCard: $('ended-view'),
  endedEyebrow: $('ended-eyebrow'),
  endedTitle: $('ended-title'),
  endedSummary: $('ended-summary'),
  dismissEnded: $('dismiss-ended'),
  historySection: $('history-section'),
  historyTotal: $('history-total'),
  dailyTotals: $('daily-totals'),
  historyList: $('history-list'),
  historyEmpty: $('history-empty'),
  replaceDialog: $('replace-dialog'),
};

const state = {
  loaded: false,
  user: null,
  active: null,
  ended: null,
  defaults: { duration_s: 1500, min_s: 60, max_s: 28800 },
  todoistConnected: false,
  tasks: [],
  selectedTask: null,
  remainingMs: 0,
  baselinePerf: 0,
  serverOffsetMs: 0,
  endsAtLocalMs: 0,
  zeroHandledFor: null,
  swRegistration: null,
  pushSubscription: null,
  vapidKey: null,
  audioCtx: null,
  deferredPrompt: null,
  durationTouched: false,
};

/* ---------- API helpers ---------- */

async function api(path, options = {}) {
  const opts = { credentials: 'same-origin', ...options };
  if (opts.body && !opts.headers) opts.headers = { 'Content-Type': 'application/json' };
  const res = await fetch(path, opts);
  if (res.status === 401) {
    location.assign('/auth/login?return_to=' + encodeURIComponent(location.pathname));
    throw new Error('unauthenticated');
  }
  return res;
}

async function errorMessage(res) {
  try {
    const data = await res.json();
    return data.error || res.statusText;
  } catch {
    return res.statusText;
  }
}

async function getJSON(path) {
  const res = await api(path);
  if (!res.ok) throw new Error(await errorMessage(res));
  return res.json();
}

async function sendJSON(method, path, body) {
  return api(path, { method, body: JSON.stringify(body) });
}

/* ---------- Server state ---------- */

async function refreshState() {
  const data = await getJSON('/api/state');
  state.user = data.user;
  state.todoistConnected = Boolean(data.todoist && data.todoist.connected);
  if (data.defaults) state.defaults = data.defaults;
  if (!state.durationTouched) {
    els.duration.value = String(Math.max(1, Math.round(state.defaults.duration_s / 60)));
  }
  els.duration.min = String(Math.max(1, Math.round(state.defaults.min_s / 60)));
  els.duration.max = String(Math.max(1, Math.round(state.defaults.max_s / 60)));
  applyServerSession(data.session, data.server_now);
  render();
}

async function loadEverything() {
  await refreshState();
  await Promise.allSettled([loadTasks(), loadHistory()]);
  state.loaded = true;
  render();
}

function applyServerSession(view, serverNow) {
  if (view && view.active) {
    state.active = view;
    state.ended = null;
    state.remainingMs = Math.max(0, (view.ends_at - serverNow) * 1000);
    state.baselinePerf = performance.now();
    state.serverOffsetMs = Date.now() - serverNow * 1000;
    state.endsAtLocalMs = view.ends_at * 1000 + state.serverOffsetMs;
    if (state.zeroHandledFor !== view.id) state.zeroHandledFor = null;
  } else {
    state.active = null;
  }
}

function handleEnded(view) {
  if (!view) return;
  const wasShowing = state.active && state.active.id === view.id;
  state.active = null;
  state.ended = view;
  if (wasShowing && view.outcome === 'completed') alertEnd(view);
  render();
  loadHistory().catch((err) => console.error(err));
}

/* ---------- Rendering ---------- */

function render() {
  if (!state.loaded) return;
  els.idle.hidden = true;
  els.active.hidden = true;
  els.ended.hidden = true;

  const email = state.user && state.user.email;
  els.userEmail.textContent = email || '';
  els.userEmail.hidden = !email;

  if (state.active) {
    renderActive();
    els.active.hidden = false;
  } else if (state.ended) {
    renderEnded();
    els.ended.hidden = false;
  } else {
    renderIdle();
    els.idle.hidden = false;
  }
  renderPushButton();
}

function renderIdle() {
  els.disconnected.hidden = state.todoistConnected;
  const min = Math.round(state.defaults.min_s / 60);
  const max = Math.round(state.defaults.max_s / 60);
  els.duration.min = String(min);
  els.duration.max = String(max);
  if (!state.durationTouched) {
    els.duration.value = String(Math.max(min, Math.round(state.defaults.duration_s / 60)));
  }
  renderTaskList();
}

function renderActive() {
  const view = state.active;
  els.activeTitle.textContent = view.task_title || 'Focus session';
  els.activeNote.textContent = view.note || '';
  els.activeNote.hidden = !view.note;
  els.activeMeta.textContent = `${formatDuration(view.planned_s)} planned · ends ${endClock()}`;
  updateClock();
}

function renderEnded() {
  const view = state.ended;
  const abandoned = view.outcome === 'abandoned';
  els.endedCard.classList.toggle('abandoned', abandoned);
  els.endedEyebrow.textContent = abandoned ? 'Session abandoned' : 'Session complete';
  els.endedTitle.textContent = abandoned ? 'Focus ended early.' : 'Nice work.';
  const title = view.task_title || 'Free session';
  els.endedSummary.textContent = `${title} · focused ${formatDuration(view.actual_s)} of ${formatDuration(view.planned_s)} planned`;
}

function updateClock() {
  if (!state.active) return;
  const remaining = state.remainingMs - (performance.now() - state.baselinePerf);
  els.clock.textContent = remaining > 0 ? formatClock(remaining) : '0:00';
  els.clock.classList.toggle('finished', remaining <= 0);
  if (remaining <= 0) {
    if (state.zeroHandledFor !== state.active.id) {
      state.zeroHandledFor = state.active.id;
      setTimeout(() => { refreshState().catch(() => {}); }, 3000);
    }
  }
}

function tick() {
  if (state.active) updateClock();
}

/* ---------- Tasks ---------- */

async function loadTasks(query = '') {
  const path = '/api/tasks' + (query ? '?q=' + encodeURIComponent(query) : '');
  const data = await getJSON(path);
  state.todoistConnected = Boolean(data.connected);
  state.tasks = data.tasks || [];
  if (state.selectedTask) {
    const still = state.tasks.find((t) => t.id === state.selectedTask.id);
    if (!still && query === '') state.selectedTask = null;
  }
  els.disconnected.hidden = state.todoistConnected;
  renderTaskList();
}

function renderTaskList() {
  els.taskList.replaceChildren();
  if (!state.todoistConnected) {
    els.taskEmpty.hidden = true;
    return;
  }
  els.taskEmpty.hidden = state.tasks.length !== 0;
  for (const task of state.tasks) {
    const li = document.createElement('li');
    const button = document.createElement('button');
    button.type = 'button';
    button.setAttribute('aria-pressed', state.selectedTask && state.selectedTask.id === task.id ? 'true' : 'false');
    const title = document.createElement('span');
    title.className = 'task-title';
    title.textContent = task.content;
    const duration = document.createElement('span');
    duration.className = 'task-duration';
    duration.textContent = task.duration_s > 0 ? formatDuration(task.duration_s) : '';
    button.append(title, duration);
    button.addEventListener('click', () => {
      state.selectedTask = state.selectedTask && state.selectedTask.id === task.id ? null : task;
      if (state.selectedTask) els.manualTitle.value = '';
      renderTaskList();
    });
    li.append(button);
    els.taskList.append(li);
  }
}

/* ---------- Actions ---------- */

function showError(target, message) {
  target.textContent = message;
  target.hidden = !message;
}

async function startSession(forceReplace = false) {
  showError(els.startError, '');
  const minutes = Number(els.duration.value);
  if (!Number.isFinite(minutes) || minutes <= 0) {
    showError(els.startError, 'Enter a duration in minutes.');
    return;
  }
  const body = {
    task_id: state.selectedTask ? state.selectedTask.id : '',
    task_title: state.selectedTask ? state.selectedTask.content : els.manualTitle.value.trim(),
    note: els.note.value.trim(),
    duration_s: Math.round(minutes * 60),
    replace: forceReplace,
  };
  const res = await sendJSON('POST', '/api/sessions', body).catch(() => null);
  if (!res) return;
  if (res.status === 409) {
    const choice = await askReplace();
    if (choice === 'replace') await startSession(true);
    return;
  }
  if (!res.ok) {
    showError(els.startError, await errorMessage(res));
    return;
  }
  const view = await res.json();
  state.ended = null;
  state.selectedTask = null;
  els.manualTitle.value = '';
  els.note.value = '';
  applyServerSession(view, view.started_at);
  render();
}

function askReplace() {
  return new Promise((resolve) => {
    const dialog = els.replaceDialog;
    const done = () => {
      dialog.removeEventListener('close', done);
      resolve(dialog.returnValue);
    };
    dialog.addEventListener('close', done);
    dialog.showModal();
  });
}

async function extendSession() {
  if (!state.active) return;
  showError(els.actionError, '');
  const res = await sendJSON('POST', `/api/sessions/${state.active.id}/extend`, { additional_s: 300 }).catch(() => null);
  if (!res) return;
  if (!res.ok) {
    showError(els.actionError, await errorMessage(res));
    return;
  }
  await res.json();
  await refreshState();
}

async function abandonSession() {
  if (!state.active) return;
  if (!confirm('Abandon this focus session?')) return;
  showError(els.actionError, '');
  const res = await sendJSON('POST', `/api/sessions/${state.active.id}/abandon`, {}).catch(() => null);
  if (!res) return;
  if (!res.ok) {
    showError(els.actionError, await errorMessage(res));
    return;
  }
  const view = await res.json();
  handleEnded(view);
}

async function logout() {
  await api('/auth/logout', { method: 'POST' }).catch(() => {});
  location.assign('/');
}

/* ---------- History ---------- */

async function loadHistory() {
  const data = await getJSON('/api/history?limit=50');
  renderHistory(data);
}

function renderHistory(data) {
  const totals = data.daily_totals || [];
  els.dailyTotals.replaceChildren();
  let allSeconds = 0;
  for (const total of totals) {
    allSeconds += total.seconds;
    const chip = document.createElement('span');
    chip.className = 'chip';
    chip.textContent = `${formatDay(total.day)} · ${formatDuration(total.seconds)}`;
    els.dailyTotals.append(chip);
  }
  els.historyTotal.textContent = allSeconds > 0 ? `${formatDuration(allSeconds)} focused` : 'No focus time yet';

  const sessions = data.sessions || [];
  els.historyList.replaceChildren();
  els.historyEmpty.hidden = sessions.length !== 0;
  for (const session of sessions) {
    const li = document.createElement('li');
    const left = document.createElement('div');
    const title = document.createElement('div');
    title.textContent = session.task_title || 'Free session';
    const badge = document.createElement('span');
    badge.className = `badge ${session.outcome || ''}`;
    badge.textContent = session.outcome || '';
    left.append(title, badge);
    const meta = document.createElement('div');
    meta.className = 'history-meta';
    meta.textContent = `${formatSessionTime(session.started_at)} · ${formatDuration(session.actual_s)} / ${formatDuration(session.planned_s)}`;
    li.append(left, meta);
    els.historyList.append(li);
  }
}

/* ---------- SSE ---------- */

function connectEvents() {
  const events = new EventSource('/api/events');
  events.addEventListener('snapshot', (event) => {
    const data = JSON.parse(event.data);
    applyServerSession(data.session, data.server_now);
    render();
  });
  const applyUpdate = (event) => {
    const data = JSON.parse(event.data);
    applyServerSession(data.session, data.server_now);
    render();
  };
  events.addEventListener('session.started', applyUpdate);
  events.addEventListener('session.extended', applyUpdate);
  events.addEventListener('session.ended', (event) => {
    const data = JSON.parse(event.data);
    handleEnded(data.session);
  });
  events.addEventListener('end', () => {
    events.close();
    setTimeout(connectEvents, 3000);
  });
}

/* ---------- Alerts ---------- */

function primeAudio() {
  if (!state.audioCtx) {
    const Ctx = window.AudioContext || window.webkitAudioContext;
    if (Ctx) state.audioCtx = new Ctx();
  }
  if (state.audioCtx && state.audioCtx.state === 'suspended') {
    state.audioCtx.resume().catch(() => {});
  }
}

function playChime() {
  const ctx = state.audioCtx;
  if (!ctx) return;
  if (ctx.state === 'suspended') ctx.resume().catch(() => {});
  const start = ctx.currentTime + 0.02;
  [880, 1174.7].forEach((freq, index) => {
    const at = start + index * 0.18;
    const osc = ctx.createOscillator();
    const gain = ctx.createGain();
    osc.type = 'sine';
    osc.frequency.value = freq;
    gain.gain.setValueAtTime(0.0001, at);
    gain.gain.exponentialRampToValueAtTime(0.18, at + 0.02);
    gain.gain.exponentialRampToValueAtTime(0.0001, at + 0.3);
    osc.connect(gain).connect(ctx.destination);
    osc.start(at);
    osc.stop(at + 0.32);
  });
}

function alertEnd(view) {
  playChime();
  const title = view.task_title || 'Focus session';
  const body = `${formatDuration(view.actual_s)} focused · ${formatDuration(view.planned_s)} planned`;
  if ('Notification' in window && Notification.permission === 'granted') {
    const options = { body: `${title} — ${body}`, icon: '/icons/icon-192.png', tag: 'focus-timer' };
    try {
      new Notification('Focus complete', options);
    } catch {
      if (state.swRegistration) {
        state.swRegistration.showNotification('Focus complete', options).catch(() => {});
      }
    }
  }
}

/* ---------- Push ---------- */

async function setupPush() {
  if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) {
    return;
  }
  try {
    state.swRegistration = await navigator.serviceWorker.register('/sw.js');
    const key = await getJSON('/api/push/public-key');
    state.vapidKey = key.public_key;
    state.pushSubscription = await state.swRegistration.pushManager.getSubscription();
    renderPushButton();
  } catch (err) {
    console.warn('push setup failed', err);
  }
}

function renderPushButton() {
  const supported = Boolean(state.swRegistration && state.vapidKey);
  els.pushBtn.hidden = !supported;
  if (!supported) return;
  if (Notification.permission === 'denied') {
    els.pushBtn.textContent = 'Alerts blocked';
    els.pushBtn.disabled = true;
    return;
  }
  els.pushBtn.disabled = false;
  els.pushBtn.textContent = state.pushSubscription ? 'Alerts on' : 'Enable alerts';
  els.pushBtn.setAttribute('aria-pressed', state.pushSubscription ? 'true' : 'false');
}

async function togglePush() {
  if (!state.swRegistration) return;
  try {
    if (state.pushSubscription) {
      const subscription = state.pushSubscription;
      const res = await sendJSON('DELETE', '/api/push/subscribe', { endpoint: subscription.endpoint });
      if (!res.ok && res.status !== 204) throw new Error(await errorMessage(res));
      await subscription.unsubscribe();
      state.pushSubscription = null;
    } else {
      const permission = await Notification.requestPermission();
      if (permission !== 'granted') return;
      const subscription = await state.swRegistration.pushManager.subscribe({
        userVisibleOnly: true,
        applicationServerKey: urlBase64ToUint8Array(state.vapidKey),
      });
      const res = await sendJSON('POST', '/api/push/subscribe', subscription.toJSON());
      if (!res.ok) {
        await subscription.unsubscribe();
        throw new Error(await errorMessage(res));
      }
      state.pushSubscription = subscription;
    }
    renderPushButton();
  } catch (err) {
    console.warn('push toggle failed', err);
    alert('Could not update notification settings: ' + err.message);
  }
}

function urlBase64ToUint8Array(base64String) {
  const padding = '='.repeat((4 - (base64String.length % 4)) % 4);
  const base64 = (base64String + padding).replace(/-/g, '+').replace(/_/g, '/');
  const raw = atob(base64);
  const output = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i += 1) output[i] = raw.charCodeAt(i);
  return output;
}

/* ---------- Install guidance ---------- */

function setupInstall() {
  const standalone =
    window.matchMedia('(display-mode: standalone)').matches || navigator.standalone === true;
  if (standalone) {
    els.install.hidden = true;
    els.installBtn.hidden = true;
    return;
  }
  const ua = navigator.userAgent;
  const isIOS = /iPad|iPhone|iPod/.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
  const isAndroid = /Android/i.test(ua);
  if (isIOS) {
    els.installText.textContent =
      'On iPhone or iPad: tap the Share button, then “Add to Home Screen”. Open the installed app, sign in, and enable alerts so the end-of-session push can reach you.';
    els.install.hidden = false;
  } else if (isAndroid) {
    els.installText.textContent =
      'In Chrome on Android: open the ⋮ menu and choose “Install app” (or “Add to Home screen”). Open the installed app once and enable alerts.';
    els.install.hidden = false;
  }

  window.addEventListener('beforeinstallprompt', (event) => {
    event.preventDefault();
    state.deferredPrompt = event;
    els.installBtn.hidden = false;
  });
  els.installBtn.addEventListener('click', async () => {
    if (!state.deferredPrompt) return;
    state.deferredPrompt.prompt();
    await state.deferredPrompt.userChoice;
    state.deferredPrompt = null;
    els.installBtn.hidden = true;
  });
}

/* ---------- Formatting ---------- */

function formatClock(ms) {
  const total = Math.max(0, Math.ceil(ms / 1000));
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const seconds = total % 60;
  if (hours > 0) return `${hours}:${pad(minutes)}:${pad(seconds)}`;
  return `${minutes}:${pad(seconds)}`;
}

function pad(n) {
  return String(n).padStart(2, '0');
}

function formatDuration(seconds) {
  const total = Math.max(0, Math.round(seconds || 0));
  const hours = Math.floor(total / 3600);
  const minutes = Math.round((total % 3600) / 60);
  if (hours > 0 && minutes > 0) return `${hours}h ${minutes}m`;
  if (hours > 0) return `${hours}h`;
  if (minutes > 0) return `${minutes}m`;
  return `${total}s`;
}

function endClock() {
  return new Date(state.endsAtLocalMs).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
}

function formatSessionTime(unix) {
  return new Date(unix * 1000).toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  });
}

function formatDay(day) {
  const date = new Date(day + 'T12:00:00');
  return date.toLocaleDateString([], { month: 'short', day: 'numeric' });
}

/* ---------- Wiring ---------- */

function bindEvents() {
  document.addEventListener('pointerdown', primeAudio);
  document.addEventListener('keydown', primeAudio);
  els.startBtn.addEventListener('click', () => startSession());
  els.extendBtn.addEventListener('click', extendSession);
  els.abandonBtn.addEventListener('click', abandonSession);
  els.dismissEnded.addEventListener('click', () => {
    state.ended = null;
    render();
    loadTasks().catch(() => {});
  });
  els.logoutBtn.addEventListener('click', logout);
  els.pushBtn.addEventListener('click', togglePush);
  els.duration.addEventListener('input', () => { state.durationTouched = true; });
  els.manualTitle.addEventListener('input', () => {
    if (els.manualTitle.value.trim() && state.selectedTask) {
      state.selectedTask = null;
      renderTaskList();
    }
  });
  els.taskSearchBtn.addEventListener('click', () => loadTasks(els.taskSearch.value.trim()).catch((err) => console.warn(err)));
  els.taskSearch.addEventListener('keydown', (event) => {
    if (event.key === 'Enter') {
      event.preventDefault();
      loadTasks(els.taskSearch.value.trim()).catch((err) => console.warn(err));
    }
  });
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) {
      refreshState().catch(() => {});
      loadHistory().catch(() => {});
    }
  });
  window.addEventListener('online', () => refreshState().catch(() => {}));
  setInterval(tick, 500);
}

async function init() {
  bindEvents();
  setupInstall();
  try {
    await loadEverything();
  } catch (err) {
    console.error('initial load failed', err);
  }
  connectEvents();
  setupPush();
  updateClock();
}

init();
