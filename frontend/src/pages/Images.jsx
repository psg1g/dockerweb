// Образы Docker: список, загрузка (pull), удаление и очистка неиспользуемых.
import React, { useState } from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { useToast } from '../Toasts.jsx';
import ImagePicker from '../components/ImagePicker.jsx';
import { Confirm, Empty, ErrorBox, PageHead, Spinner } from '../components/ui.jsx';

// Images — страница образов: поиск и загрузка (pull), список, удаление и очистка неиспользуемых.
export default function Images() {
  const toast = useToast();
  // Интервал 0 — список не обновляется сам, только по кнопке «Обновить» и после действий.
  const { data, error, loading, reload } = usePolling(api.images, 0);
  // Введённое имя образа (с тегом или без).
  const [ref, setRef] = useState('');
  // Признак «идёт загрузка»: блокирует кнопку, чтобы не нажать дважды.
  const [pulling, setPulling] = useState(false);
  // Что сейчас подтверждаем: {prune: true} — очистку, {image} — удаление выбранного образа.
  const [confirm, setConfirm] = useState(null);

  // Загрузка образа: загрузка может идти долго, поэтому показываем состояние «Загрузка…».
  const pull = async (e) => {
    e.preventDefault();
    setPulling(true);
    try {
      await api.pullImage(ref.trim());
      toast.ok(`Образ ${ref} загружен`);
      setRef('');
      reload();
    } catch (er) {
      toast.err(er);
    } finally {
      setPulling(false);
    }
  };
  // Образ без имени (<none>) показываем по идентификатору, остальные — как имя:тег.
  const name = (i) => (i.repository === '<none>' ? i.id : `${i.repository}:${i.tag}`);
  // Общая обёртка для действий: выполнить, показать уведомление и обновить список; ошибку — в уведомление.
  const run = async (fn, ok) => {
    try {
      await fn();
      toast.ok(ok);
      reload();
    } catch (e) {
      toast.err(e);
    }
  };

  return (
    <>
      <PageHead title="Образы">
        <button className="btn" onClick={reload}>Обновить</button>
        <button className="btn danger" onClick={() => setConfirm({ prune: true })}>Удалить неиспользуемые</button>
      </PageHead>
      <form className="toolbar" onSubmit={pull}>
        {/* Поле имени образа с подсказками из Docker Hub. */}
        <ImagePicker value={ref} onChange={setRef} />
        <button className="btn primary" disabled={pulling}>{pulling ? 'Загрузка…' : 'Pull'}</button>
      </form>
      <ErrorBox error={error} onRetry={reload} />
      {loading && !data ? <Spinner /> : !data || data.length === 0 ? <Empty>Образов нет.</Empty> : (
        <div className="card tablewrap">
          <table>
            <thead><tr><th>Образ</th><th>ID</th><th>Создан</th><th>Размер</th><th /></tr></thead>
            <tbody>
              {data.map((i) => (
                <tr key={i.id + i.repository + i.tag}>
                  <td className="mono">{name(i)}</td><td className="mono small">{i.id.slice(0, 12)}</td><td className="small">{i.createdAt}</td><td>{i.size}</td>
                  <td className="rowactions"><button className="btn small danger" onClick={() => setConfirm({ image: i })}>Удалить</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {/* Окна подтверждения: опасные действия выполняются только после согласия. */}
      {confirm && confirm.prune && (
        <Confirm danger title="Очистить образы?" text="Будут удалены все образы, не используемые ни одним контейнером (docker image prune -a)." confirmLabel="Удалить" onClose={() => setConfirm(null)} onConfirm={() => run(api.pruneImages, 'Неиспользуемые образы удалены')} />
      )}
      {confirm && confirm.image && (
        <Confirm danger title="Удалить образ?" text={`Образ «${name(confirm.image)}» будет удалён.`} confirmLabel="Удалить" onClose={() => setConfirm(null)} onConfirm={() => run(() => api.removeImage(name(confirm.image)), 'Образ удалён')} />
      )}
    </>
  );
}
