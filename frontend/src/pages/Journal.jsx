// Журнал действий текущего сеанса (кто что запускал/удалял и чем закончилось).
import React from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { Empty, ErrorBox, PageHead, Spinner, fmtTime } from '../components/ui.jsx';

export default function Journal() {
  const { data, error, loading, reload } = usePolling(api.journal, 5000);
  return (
    <>
      <PageHead title="Журнал действий">
        <button className="btn" onClick={reload}>Обновить</button>
      </PageHead>
      <p className="muted">Журнал хранится в памяти сервера и очищается при завершении сеанса.</p>
      <ErrorBox error={error} onRetry={reload} />
      {loading && !data ? <Spinner /> : !data || data.length === 0 ? <Empty>Действий пока не было.</Empty> : (
        <div className="card tablewrap">
          <table>
            <thead><tr><th>Время</th><th>Действие</th><th>Объект</th><th>Результат</th></tr></thead>
            <tbody>
              {data.map((e, i) => (
                <tr key={i}>
                  <td className="small">{fmtTime(e.time)}</td><td>{e.action}</td><td className="mono">{e.object}</td>
                  <td>{e.success ? <span className="badge ok">успешно</span> : <span className="badge bad">ошибка</span>}{e.message && <div className="muted small">{e.message}</div>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
