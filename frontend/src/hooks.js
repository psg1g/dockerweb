// Свои React-хуки: usePolling — периодическое обновление данных с сервера,
// useHashRoute/navigate — простейшая навигация по части адреса после #.
import { useCallback, useEffect, useRef, useState } from 'react';

// usePolling периодически вызывает fn; пауза, пока вкладка скрыта.
export function usePolling(fn, intervalMs = 5000, deps = []) {
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const [loading, setLoading] = useState(true);
  const fnRef = useRef(fn);
  fnRef.current = fn;

  const reload = useCallback(async () => {
    try {
      const d = await fnRef.current();
      setData(d);
      setError(null);
    } catch (e) {
      setError(e);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    setLoading(true);
    reload();
    if (!intervalMs) return undefined;
    const t = setInterval(() => {
      if (!document.hidden) reload();
    }, intervalMs);
    return () => clearInterval(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [intervalMs, reload, ...deps]);

  return { data, error, loading, reload };
}

// useHashRoute — минимальный маршрутизатор на location.hash.
export function useHashRoute() {
  const get = () => window.location.hash.replace(/^#/, '') || '/';
  const [route, setRoute] = useState(get);
  useEffect(() => {
    const on = () => setRoute(get());
    window.addEventListener('hashchange', on);
    return () => window.removeEventListener('hashchange', on);
  }, []);
  return route;
}

// navigate — переходит на страницу, меняя адрес после # (маршрутизация без перезагрузки).
export function navigate(path) {
  window.location.hash = path;
}
