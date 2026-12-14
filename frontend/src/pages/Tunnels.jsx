// Проброс портов: открыть/закрыть SSH-туннель и посмотреть трафик и число соединений.
import React, { useState } from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { useToast } from '../Toasts.jsx';
import { Empty, ErrorBox, PageHead, Spinner, fmtBytes } from '../components/ui.jsx';

// Tunnels — страница проброса портов: форма открытия туннеля и таблица открытых туннелей со счётчиками.
export default function Tunnels() {
  const toast = useToast();
  const { data, error, loading, reload } = usePolling(api.tunnels, 3000);
  const [f, setF] = useState({ localPort: '', remoteHost: '127.0.0.1', remotePort: '' });
  const set = (k) => (e) => setF({ ...f, [k]: e.target.value });

  const open = async (e) => {
    e.preventDefault();
    try {
      const t = await api.openTunnel({ localPort: Number(f.localPort) || 0, remoteHost: f.remoteHost.trim(), remotePort: Number(f.remotePort) });
      toast.ok(`Туннель открыт: ${t.localAddr} → ${t.remoteHost}:${t.remotePort}`);
      setF({ ...f, localPort: '', remotePort: '' });
      reload();
    } catch (er) {
      toast.err(er);
    }
  };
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
      <form className="toolbar" onSubmit={open}>
        <input placeholder="локальный порт (пусто — любой свободный)" value={f.localPort} onChange={set('localPort')} inputMode="numeric" />
        <input placeholder="удалённый хост" value={f.remoteHost} onChange={set('remoteHost')} required />
        <input placeholder="удалённый порт" value={f.remotePort} onChange={set('remotePort')} inputMode="numeric" required />
        <button className="btn primary">Открыть</button>
      </form>
      <ErrorBox error={error} onRetry={reload} />
      {loading && !data ? <Spinner /> : !data || data.length === 0 ? <Empty>Активных туннелей нет.</Empty> : (
        <div className="card tablewrap">
          <table>
            <thead><tr><th>Локально</th><th>Назначение</th><th>Соединений</th><th>Трафик ↓/↑</th><th /></tr></thead>
            <tbody>
              {data.map((t) => (
                <tr key={t.id}>
                  <td className="mono"><a href={`http://${t.localAddr}`} target="_blank" rel="noreferrer">{t.localAddr}</a></td>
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
