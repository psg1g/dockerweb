// Клиент REST API. Сеанс хранится в HttpOnly-cookie, поэтому всегда credentials: 'include'.
// По умолчанию API ищем на том же имени хоста, что и страница (порт 8080).
// Это важно: localhost и 127.0.0.1 для браузера — разные «сайты», и cookie
// сеанса (SameSite=Lax) между ними не передаётся.
const defaultBase = `${window.location.protocol}//${window.location.hostname}:8080`;
// BASE — адрес серверной части; задаётся VITE_API_URL, иначе берётся по умолчанию (см. выше).
export const BASE = (import.meta.env.VITE_API_URL || defaultBase).replace(/\/$/, '');

export class ApiError extends Error {
  constructor(status, code, message, details) {
    super(message);
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

let onUnauthorized = () => {};
// setUnauthorizedHandler — App задаёт функцию, которая вызывается при ответе 401 «нет сеанса» и возвращает на страницу входа.
export function setUnauthorizedHandler(fn) {
  onUnauthorized = fn;
}

// request — единая функция запросов: добавляет cookie, разбирает JSON и превращает ошибки сервера в ApiError.
async function request(method, path, body) {
  let res;
  try {
    res = await fetch(BASE + path, {
      method,
      credentials: 'include',
      headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch {
    throw new ApiError(0, 'network', 'Бэкенд недоступен. Проверьте, что сервер запущен и разрешён CORS.');
  }
  const text = await res.text();
  let data = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }
  if (!res.ok) {
    const e = data && data.error ? data.error : {};
    const err = new ApiError(res.status, e.code || 'error', e.message || `Ошибка ${res.status}`, e.details);
    if (res.status === 401 && err.code === 'no_session') onUnauthorized();
    throw err;
  }
  return data;
}

// Развёртывание проекта: ответ — поток текста (ход выполнения). Читаем его по мере поступления
// и отдаём куски в onText. Ошибки проверки данных приходят обычным JSON (как у остальных методов).
async function deployRequest(form, onText) {
  let res;
  try {
    res = await fetch(BASE + '/api/deploy', { method: 'POST', credentials: 'include', body: form });
  } catch {
    throw new ApiError(0, 'network', 'Бэкенд недоступен. Проверьте, что сервер запущен и разрешён CORS.');
  }
  if (!res.ok) {
    let e = {};
    try {
      e = (await res.json()).error || {};
    } catch {
      e = {};
    }
    const err = new ApiError(res.status, e.code || 'error', e.message || `Ошибка ${res.status}`, e.details);
    if (res.status === 401 && err.code === 'no_session') onUnauthorized();
    throw err;
  }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    onText(dec.decode(value, { stream: true }));
  }
}

const q = encodeURIComponent;

// api — набор функций по одной на каждый маршрут серверной части; страницы используют только их.
export const api = {
  health: () => request('GET', '/api/health'),
  connect: (p) => request('POST', '/api/connect', p),
  disconnect: () => request('POST', '/api/disconnect'),
  session: () => request('GET', '/api/session'),
  overview: () => request('GET', '/api/overview'),
  // params: { page, perPage, q, action, status, from, to } — пустые значения не отправляются.
  journal: (params = {}) => {
    const qs = Object.entries(params).filter(([, v]) => v !== '' && v != null).map(([k, v]) => `${k}=${q(v)}`).join('&');
    return request('GET', `/api/journal${qs ? `?${qs}` : ''}`);
  },

  containers: () => request('GET', '/api/containers'),
  runContainer: (o) => request('POST', '/api/containers', o),
  inspect: (id) => request('GET', `/api/containers/${q(id)}`),
  action: (id, a) => request('POST', `/api/containers/${q(id)}/${a}`),
  removeContainer: (id, force) => request('DELETE', `/api/containers/${q(id)}${force ? '?force=true' : ''}`),
  stats: (id) => request('GET', `/api/containers/${q(id)}/stats`),
  logs: (id, tail = 200) => request('GET', `/api/containers/${q(id)}/logs?tail=${tail}`),
  logStreamUrl: (id, tail = 100) => `${BASE}/api/containers/${q(id)}/logs/stream?tail=${tail}`,

  images: () => request('GET', '/api/images'),
  deploy: deployRequest,
  searchImages: (term) => request('GET', `/api/images/search?q=${q(term)}`),
  pullImage: (ref) => request('POST', '/api/images/pull', { ref }),
  removeImage: (ref, force) => request('DELETE', `/api/images?ref=${q(ref)}${force ? '&force=true' : ''}`),
  pruneImages: () => request('POST', '/api/images/prune'),

  volumes: () => request('GET', '/api/volumes'),
  createVolume: (name) => request('POST', '/api/volumes', { name }),
  removeVolume: (name, force) => request('DELETE', `/api/volumes/${q(name)}${force ? '?force=true' : ''}`),
  pruneVolumes: () => request('POST', '/api/volumes/prune'),

  tunnels: () => request('GET', '/api/tunnels'),
  openTunnel: (t) => request('POST', '/api/tunnels', t),
  closeTunnel: (id) => request('DELETE', `/api/tunnels/${id}`),
};
