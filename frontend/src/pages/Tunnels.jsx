// Проброс портов: открыть/закрыть SSH-туннель и посмотреть трафик и число соединений.
import React, { useState } from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { useToast } from '../Toasts.jsx';
import { Empty, ErrorBox, PageHead, Spinner, fmtBytes } from '../components/ui.jsx';

// Tunnels — страница проброса портов: форма открытия туннеля и таблица открытых туннелей со счётчиками.
export default function Tunnels() {
  const toast = useToast();
  // Список туннелей обновляется сам каждые 3 секунды, чтобы счётчики трафика менялись на глазах.
  const { data, error, loading, reload } = usePolling(api.tunnels, 3000);
  // Поля формы хранятся одним объектом; пустой локальный порт означает «выбрать любой свободный».
  const [f, setF] = useState({ localPort: '', remoteHost: '127.0.0.1', remotePort: '' });
  // set('поле') возвращает обработчик, который записывает введённое значение в нужное поле формы.
  const set = (k) => (e) => setF({ ...f, [k]: e.target.value });

  // Открытие туннеля: превращаем текст полей в числа и отправляем на сервер.
  const open = async (e) => {
    e.preventDefault();
    try {
      // Number('') даёт 0 — сервер понимает это как «любой свободный порт».
      const t = await api.openTunnel({ localPort: Number(f.localPort) || 0, remoteHost: f.remoteHost.trim(), remotePort: Number(f.remotePort) });
      toast.ok(`Туннель открыт: ${t.localAddr} → ${t.remoteHost}:${t.remotePort}`);
      // Очищаем порты, но оставляем адрес хоста — удобно открывать несколько туннелей подряд.
      setF({ ...f, localPort: '', remotePort: '' });
      reload();
    } catch (er) {
      toast.err(er);
    }
  };
  // Закрытие туннеля по его номеру; сервер освобождает локальный порт.
  const close = async (id) => {
    try {
      await api.closeTunnel(id);
      toast.ok('Туннель закрыт');
      reload();
    } catch (er) {
      toast.err(er);
    }
  };

  return (
    <>
      <PageHead title="Проброс портов" />
      <p className="muted">Аналог <span className="mono">ssh -L</span>: локальный порт на машине, где запущен бэкенд (только 127.0.0.1), пересылается на адрес, доступный с Docker-хоста. Туннели закрываются вместе с SSH-соединением.</p>
      {/* Форма открытия туннеля: локальный порт (необязательно), удалённый хост и порт. */}
      <form className="toolbar" onSubmit={open}>
        <input placeholder="локальный порт (пусто — любой свободный)" value={f.localPort} onChange={set('localPort')} inputMode="numeric" />
        <input placeholder="удалённый хост" value={f.remoteHost} onChange={set('remoteHost')} required />
        <input placeholder="удалённый порт" value={f.remotePort} onChange={set('remotePort')} inputMode="numeric" required />
        <button className="btn primary">Открыть</button>
      </form>
      <ErrorBox error={error} onRetry={reload} />
      {/* Три состояния: идёт первая загрузка — крутилка; туннелей нет — подсказка; иначе таблица. */}
      {loading && !data ? <Spinner /> : !data || data.length === 0 ? <Empty>Активных туннелей нет.</Empty> : (
        <div className="card tablewrap">
          <table>
            <thead><tr><th>Локально</th><th>Назначение</th><th>Соединений</th><th>Трафик ↓/↑</th><th /></tr></thead>
            <tbody>
              {data.map((t) => (
                <tr key={t.id}>
                  {/* Адрес на этой машине, открывается в новой вкладке (браузеру можно сразу перейти по нему). */}
                  <td className="mono"><a href={`http://${t.localAddr}`} target="_blank" rel="noreferrer">{t.localAddr}</a></td>
                  {/* Куда ведёт туннель; если последнее соединение не удалось, ниже показывается причина. */}
                  <td className="mono">{t.remoteHost}:{t.remotePort}{t.lastError && <div className="warn-text small">{t.lastError}</div>}</td>
                  <td>{t.activeConns} акт. / {t.totalConns} всего</td>
                  <td>{fmtBytes(t.bytesIn)} / {fmtBytes(t.bytesOut)}</td>
                  <td className="rowactions"><button className="btn small danger" onClick={() => close(t.id)}>Закрыть</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
