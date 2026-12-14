// Тома Docker: список с указанием, какие контейнеры их используют, создание, удаление, очистка.
import React, { useState } from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { useToast } from '../Toasts.jsx';
import { Confirm, Empty, ErrorBox, PageHead, Spinner } from '../components/ui.jsx';

// Volumes — страница томов: создание, список с указанием контейнеров, использующих том, удаление.
export default function Volumes() {
  const toast = useToast();
  const { data, error, loading, reload } = usePolling(api.volumes, 0);
  // Имя создаваемого тома.
  const [name, setName] = useState('');
  const [confirm, setConfirm] = useState(null);

  // Общая обёртка для действий: выполнить, показать уведомление и обновить список.
  const run = async (fn, ok) => {
    try {
      await fn();
      toast.ok(ok);
      reload();
    } catch (e) {
      toast.err(e);
    }
  };
  // Создание тома; после успеха поле имени очищается.
  const create = (e) => {
    e.preventDefault();
    run(() => api.createVolume(name.trim()), `Том ${name} создан`).then(() => setName(''));
  };

  return (
    <>
      <PageHead title="Тома">
        <button className="btn" onClick={reload}>Обновить</button>
        <button className="btn danger" onClick={() => setConfirm({ prune: true })}>Удалить неиспользуемые</button>
      </PageHead>
      <form className="toolbar" onSubmit={create}>
        <input placeholder="имя нового тома" value={name} onChange={(e) => setName(e.target.value)} required />
        <button className="btn primary">Создать</button>
      </form>
      <ErrorBox error={error} onRetry={reload} />
      {loading && !data ? <Spinner /> : !data || data.length === 0 ? <Empty>Томов нет.</Empty> : (
        <div className="card tablewrap">
          <table>
            <thead><tr><th>Имя</th><th>Драйвер</th><th>Используется</th><th /></tr></thead>
            <tbody>
              {data.map((v) => (
                <tr key={v.name}>
                  <td className="mono">{v.name}<div className="muted small">{v.mountpoint}</div></td>
                  <td>{v.driver}</td>
                  {/* Показываем, какие контейнеры используют том: так видно, что удаление затронет эти контейнеры. */}
                  <td className="small">{v.usedBy && v.usedBy.length ? v.usedBy.join(', ') : <span className="muted">не используется</span>}</td>
                  <td className="rowactions"><button className="btn small danger" onClick={() => setConfirm({ vol: v })}>Удалить</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {/* Подтверждение очистки: удаляются тома, не подключённые ни к одному контейнеру. */}
      {confirm && confirm.prune && (
        <Confirm danger title="Очистить тома?" text="Будут удалены все тома, не подключённые ни к одному контейнеру. Данные в них пропадут." confirmLabel="Удалить" onClose={() => setConfirm(null)} onConfirm={() => run(api.pruneVolumes, 'Неиспользуемые тома удалены')} />
      )}
      {/* Подтверждение удаления тома: данные внутри тома пропадут безвозвратно. */}
      {confirm && confirm.vol && (
        <Confirm danger title="Удалить том?" text={`Том «${confirm.vol.name}» и все данные в нём будут удалены.${confirm.vol.usedBy && confirm.vol.usedBy.length ? ' Том используется контейнерами — Docker может отказать.' : ''}`} confirmLabel="Удалить" onClose={() => setConfirm(null)} onConfirm={() => run(() => api.removeVolume(confirm.vol.name), 'Том удалён')} />
      )}
    </>
  );
}
