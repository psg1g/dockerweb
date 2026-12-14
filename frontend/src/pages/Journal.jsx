// Журнал действий текущего сеанса: фильтры (поиск, действие, результат, даты) и пагинация.
// Фильтрация и деление на страницы выполняются на бэкенде (GET /api/journal?...).
import React, { useEffect, useState } from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { Empty, ErrorBox, PageHead, Spinner, fmtTime } from '../components/ui.jsx';

const emptyFilters = { q: '', action: '', status: '', from: '', to: '' };

// Даты из <input type="date"> (локальные) переводим в границы суток в формате RFC3339.
const dayStart = (d) => (d ? new Date(`${d}T00:00:00`).toISOString() : '');
const dayEnd = (d) => (d ? new Date(`${d}T23:59:59.999`).toISOString() : '');

// Journal — страница журнала действий: поиск, фильтры (действие, результат, даты) и постраничный вывод; всё считает сервер.
export default function Journal() {
  const [f, setF] = useState(emptyFilters);
  const [q, setQ] = useState('');       // текст поиска, применяемый с задержкой
  const [page, setPage] = useState(1);
  const [perPage, setPerPage] = useState(20);

  // Поиск по тексту отправляем не на каждую букву, а через 0,4 с после паузы.
  useEffect(() => {
    const t = setTimeout(() => { setQ(f.q); setPage(1); }, 400);
    return () => clearTimeout(t);
  }, [f.q]);

  const params = { page, perPage, q, action: f.action, status: f.status, from: dayStart(f.from), to: dayEnd(f.to) };
  const { data, error, loading, reload } = usePolling(() => api.journal(params), 5000, [page, perPage, q, f.action, f.status, f.from, f.to]);

  const set = (k) => (e) => { setF({ ...f, [k]: e.target.value }); if (k !== 'q') setPage(1); };
  const reset = () => { setF(emptyFilters); setQ(''); setPage(1); };
  const filtered = f.q || f.action || f.status || f.from || f.to;

  return (
    <>
      <PageHead title="Журнал действий">
        <button className="btn" onClick={reload}>Обновить</button>
      </PageHead>
      <p className="muted">Журнал хранится в памяти сервера (последние 200 записей) и очищается при завершении сеанса.</p>

      <div className="filters">
        <input className="grow" placeholder="Поиск по журналу" value={f.q} onChange={set('q')} />
        <select value={f.action} onChange={set('action')} title="Действие">
          <option value="">Все действия</option>
          {(data ? data.actions : []).map((a) => <option key={a} value={a}>{a}</option>)}
        </select>
        <select value={f.status} onChange={set('status')} title="Результат">
          <option value="">Любой результат</option><option value="ok">Успешно</option><option value="error">Ошибки</option>
        </select>
        <input type="date" value={f.from} onChange={set('from')} title="С даты" />
        <input type="date" value={f.to} onChange={set('to')} title="По дату" />
        {filtered && <button className="btn" onClick={reset}>Сбросить</button>}
      </div>

      <ErrorBox error={error} onRetry={reload} />
      {loading && !data ? <Spinner /> : !data || data.items.length === 0 ? (
        <Empty>{filtered ? 'По этим условиям записей нет.' : 'Действий пока не было.'}</Empty>
      ) : (
        <>
          <div className="card tablewrap">
            <table>
              <thead><tr><th>Время</th><th>Действие</th><th>Объект</th><th>Результат</th></tr></thead>
              <tbody>
                {data.items.map((e, i) => (
                  <tr key={`${e.time}-${i}`}>
                    <td className="small">{fmtTime(e.time)}</td><td>{e.action}</td><td className="mono">{e.object}</td>
                    <td>{e.success ? <span className="badge ok">успешно</span> : <span className="badge bad">ошибка</span>}{e.message && <div className="muted small">{e.message}</div>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="pager">
            <span className="muted small">Найдено записей: {data.total}</span>
            <span className="pages">
              <button className="btn small" disabled={data.page <= 1} onClick={() => setPage(1)}>«</button>
              <button className="btn small" disabled={data.page <= 1} onClick={() => setPage(data.page - 1)}>‹ Назад</button>
              <span>Страница {data.page} из {data.pages}</span>
              <button className="btn small" disabled={data.page >= data.pages} onClick={() => setPage(data.page + 1)}>Вперёд ›</button>
              <button className="btn small" disabled={data.page >= data.pages} onClick={() => setPage(data.pages)}>»</button>
            </span>
            <label className="muted small">На странице:{' '}
              <select style={{ width: 'auto' }} value={perPage} onChange={(e) => { setPerPage(Number(e.target.value)); setPage(1); }}>
                {[10, 20, 50, 100].map((n) => <option key={n} value={n}>{n}</option>)}
              </select>
            </label>
          </div>
        </>
      )}
    </>
  );
}
