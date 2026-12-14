// Страница одного контейнера: нагрузка (CPU/память/сеть), живые логи через SSE
// (EventSource — сервер сам присылает новые строки), параметры (порты, тома, окружение) и сырой inspect.
import React, { useEffect, useRef, useState } from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { useToast } from '../Toasts.jsx';
import { ErrorBox, PageHead, Spinner, StateBadge } from '../components/ui.jsx';

const MAX_LINES = 1000;

// ContainerDetail — страница контейнера: состояние и нагрузка, вкладки «Логи» (поток SSE), «Параметры» и «Inspect (JSON)».
export default function ContainerDetail({ id }) {
  const toast = useToast();
  const insp = usePolling(() => api.inspect(id), 0, [id]);
  const stats = usePolling(() => api.stats(id), 4000, [id]);
  const [tab, setTab] = useState('logs');

  // Бэкенд отдаёт сам объект docker inspect (не массив).
  const c = Array.isArray(insp.data) ? insp.data[0] : insp.data;
  const state = c && c.State && c.State.Status;

  const act = async (a) => {
    try {
      await api.action(id, a);
      toast.ok(`Действие «${a}» выполнено`);
      insp.reload();
    } catch (e) {
      toast.err(e);
    }
  };

  return (
    <>
      <PageHead title={c ? c.Name.replace(/^\//, '') : 'Контейнер'}>
        <a className="btn" href="#/containers">← Назад</a>
        {state === 'running' ? (
          <>
            <button className="btn" onClick={() => act('restart')}>Рестарт</button>
            <button className="btn" onClick={() => act('stop')}>Стоп</button>
            <button className="btn" onClick={() => act('pause')}>Пауза</button>
          </>
        ) : state === 'paused' ? (
          <button className="btn" onClick={() => act('unpause')}>Продолжить</button>
        ) : (
          <button className="btn" onClick={() => act('start')}>Старт</button>
        )}
      </PageHead>
      <ErrorBox error={insp.error} onRetry={insp.reload} />
      {insp.loading && !c ? <Spinner /> : c && (
        <>
          <div className="grid stats">
            <div className="card stat"><div className="muted small">Состояние</div><div className="big"><StateBadge state={state} /></div></div>
            <div className="card stat"><div className="muted small">CPU</div><div className="big">{stats.data ? stats.data.cpu : '—'}</div></div>
            <div className="card stat"><div className="muted small">Память</div><div className="big small-big">{stats.data ? stats.data.memUsage : '—'}</div><div className="muted small">{stats.data && stats.data.memPerc}</div></div>
            <div className="card stat"><div className="muted small">Сеть</div><div className="big small-big">{stats.data ? stats.data.netIO : '—'}</div></div>
          </div>
          <div className="tabs bar">
            {[['logs', 'Логи'], ['info', 'Параметры'], ['raw', 'Inspect (JSON)']].map(([k, l]) => (
              <button key={k} className={tab === k ? 'on' : ''} onClick={() => setTab(k)}>{l}</button>
            ))}
          </div>
          {tab === 'logs' && <LogViewer id={id} />}
          {tab === 'info' && <Info c={c} />}
          {tab === 'raw' && <pre className="logbox">{JSON.stringify(c, null, 2)}</pre>}
        </>
      )}
    </>
  );
}

// Info — вкладка «Параметры»: порты, тома, переменные окружения и политика перезапуска из inspect.
function Info({ c }) {
  const ports = Object.entries((c.NetworkSettings && c.NetworkSettings.Ports) || {});
  return (
    <div className="card">
      <dl className="kv">
        <dt>ID</dt><dd className="mono">{c.Id}</dd>
        <dt>Образ</dt><dd className="mono">{c.Config && c.Config.Image}</dd>
        <dt>Создан</dt><dd>{c.Created}</dd>
        <dt>Перезапуск</dt><dd>{(c.HostConfig && c.HostConfig.RestartPolicy && c.HostConfig.RestartPolicy.Name) || 'no'}</dd>
        <dt>Порты</dt>
        <dd className="mono">{ports.length ? ports.map(([k, v]) => `${k} → ${v ? v.map((x) => `${x.HostIp || ''}:${x.HostPort}`).join(', ') : 'не опубликован'}`).join('\n') : '—'}</dd>
        <dt>Тома</dt>
        <dd className="mono">{(c.Mounts || []).map((m) => `${m.Name || m.Source} → ${m.Destination}${m.RW ? '' : ' (ro)'}`).join('\n') || '—'}</dd>
        <dt>Окружение</dt>
        <dd className="mono">{((c.Config && c.Config.Env) || []).join('\n') || '—'}</dd>
      </dl>
    </div>
  );
}

// Живые логи через SSE (EventSource). Cookie сеанса уходит благодаря withCredentials.
function LogViewer({ id }) {
  const [lines, setLines] = useState([]);
  const [status, setStatus] = useState('connecting');
  const [follow, setFollow] = useState(true);
  const box = useRef(null);

  useEffect(() => {
    setLines([]);
    const es = new EventSource(api.logStreamUrl(id), { withCredentials: true });
    es.onopen = () => setStatus('live');
    es.onmessage = (e) => setLines((l) => {
      const n = [...l, e.data];
      return n.length > MAX_LINES ? n.slice(n.length - MAX_LINES) : n;
    });
    es.addEventListener('end', () => {
      setStatus('ended');
      es.close();
    });
    es.addEventListener('error', (e) => {
      if (e.data) setLines((l) => [...l, `[ошибка] ${e.data}`]);
      setStatus(es.readyState === EventSource.CLOSED ? 'ended' : 'reconnecting');
      // Без закрытия EventSource переподключался бы сам и дублировал строки.
      es.close();
    });
    return () => es.close();
  }, [id]);

  useEffect(() => {
    if (follow && box.current) box.current.scrollTop = box.current.scrollHeight;
  }, [lines, follow]);

  const label = { connecting: 'подключение…', live: 'идёт поток', ended: 'поток завершён', reconnecting: 'обрыв' }[status];
  return (
    <div>
      <div className="logbar">
        <span className="muted small">{label} · строк: {lines.length}</span>
        <label className="inline"><input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} /> прокручивать</label>
        <button className="btn small" onClick={() => setLines([])}>Очистить</button>
      </div>
      <pre className="logbox" ref={box}>{lines.length ? lines.join('\n') : 'Логов пока нет.'}</pre>
    </div>
  );
}
