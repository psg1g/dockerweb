// Обзор: версия Docker, число контейнеров и образов, память/CPU сервера, занятое место на диске.
import React from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { ErrorBox, PageHead, Spinner, fmtBytes } from '../components/ui.jsx';

// Dashboard — страница «Обзор»: число контейнеров по состояниям, версия Docker, сведения о сервере и место на диске.
export default function Dashboard() {
  // Сводка обновляется сама раз в 10 секунд: данные меняются редко, лишнюю нагрузку на SSH создавать не нужно.
  const { data, error, loading, reload } = usePolling(api.overview, 10000);
  // Пока первый ответ не пришёл, показываем только крутилку.
  if (loading && !data) return <Spinner />;
  // ov — сведения о Docker и сервере (docker info); до ответа его нет, поэтому ниже везде проверка «ov &&».
  const ov = data && data.overview;
  return (
    <>
      <PageHead title="Обзор сервера">
        <button className="btn" onClick={reload}>Обновить</button>
      </PageHead>
      <ErrorBox error={error} onRetry={reload} />
      {ov && (
        <>
          {/* Верхний ряд карточек с главными числами. */}
          <div className="grid stats">
            <Stat label="Контейнеров" value={ov.containers} sub={`запущено ${ov.containersRunning}, остановлено ${ov.containersStopped}`} />
            <Stat label="Образов" value={ov.images} />
            <Stat label="Docker" value={ov.serverVersion} />
            <Stat label="Память" value={fmtBytes(ov.memTotal)} sub={`${ov.cpus} CPU`} />
          </div>
          <div className="card">
            {/* Сведения о самом сервере: имя, операционная система, версия ядра. */}
            <h3>Хост</h3>
            <dl className="kv">
              <dt>Имя</dt><dd>{ov.name}</dd>
              <dt>ОС</dt><dd>{ov.os}</dd>
              <dt>Ядро</dt><dd>{ov.kernel}</dd>
            </dl>
          </div>
          {/* Сколько места занимают образы, контейнеры и тома и сколько из него можно освободить (docker system df). */}
          {ov.disk && ov.disk.length > 0 && (
            <div className="card">
              <h3>Дисковое пространство Docker</h3>
              <div className="tablewrap">
                <table>
                  <thead><tr><th>Тип</th><th>Всего</th><th>Активно</th><th>Размер</th><th>Можно освободить</th></tr></thead>
                  <tbody>
                    {ov.disk.map((d) => (
                      <tr key={d.type}><td>{d.type}</td><td>{d.total}</td><td>{d.active}</td><td>{d.size}</td><td>{d.reclaimable}</td></tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          )}
        </>
      )}
    </>
  );
}

// Stat — карточка с одним показателем.
function Stat({ label, value, sub }) {
  return (
    <div className="card stat">
      <div className="muted small">{label}</div>
      <div className="big">{value}</div>
      {sub && <div className="muted small">{sub}</div>}
    </div>
  );
}
