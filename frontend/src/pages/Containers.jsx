// Список контейнеров: поиск, фильтр, сортировка, кнопки старт/стоп/рестарт/удаление
// (удаление — с подтверждением) и форма запуска нового контейнера. Список обновляется каждые 5 секунд.
import ImagePicker from '../components/ImagePicker.jsx';
import React, { useMemo, useState } from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { useToast } from '../Toasts.jsx';
import { Confirm, Empty, ErrorBox, Modal, PageHead, Spinner, StateBadge } from '../components/ui.jsx';

// lines — превращает многострочное поле формы в список непустых строк (по одному порту, переменной или тому в строке).
const lines = (s) => s.split('\n').map((x) => x.trim()).filter(Boolean);

// Containers — страница списка контейнеров: поиск, фильтры, сортировка и кнопки управления.
export default function Containers() {
  const toast = useToast();
  // Список обновляется сам каждые 5 секунд, поэтому состояния («запущен», «остановлен») всегда свежие.
  const { data, error, loading, reload } = usePolling(api.containers, 5000);
  // Поисковая строка.
  const [q, setQ] = useState('');
  // Фильтр по состоянию: all — все, running — запущенные, stopped — остальные.
  const [filter, setFilter] = useState('all');
  // Поле сортировки: name, image или state.
  const [sort, setSort] = useState('name');
  // Какая кнопка сейчас выполняется (идентификатор + действие); пока оно не завершится, остальные кнопки заблокированы.
  const [busy, setBusy] = useState('');
  // Контейнер, удаление которого ждёт подтверждения (null — окна нет).
  const [confirm, setConfirm] = useState(null);
  // Показывать ли окно запуска нового контейнера.
  const [showRun, setShowRun] = useState(false);

  // Фильтрация и сортировка выполняются на клиенте; useMemo пересчитывает список только при изменении данных или условий.
  const list = useMemo(() => {
    let l = (data || []).filter((c) => (filter === 'all' ? true : filter === 'running' ? c.state === 'running' : c.state !== 'running'));
    // Поиск без учёта регистра сразу по имени, образу и идентификатору.
    if (q) l = l.filter((c) => (c.name + c.image + c.id).toLowerCase().includes(q.toLowerCase()));
    return [...l].sort((a, b) => String(a[sort]).localeCompare(String(b[sort])));
  }, [data, q, filter, sort]);

  // Старт, стоп или рестарт контейнера: на время выполнения блокируем кнопки, потом обновляем список.
  const act = async (c, a) => {
    setBusy(c.id + a);
    try {
      await api.action(c.id, a);
      toast.ok(`${c.name}: ${a} — выполнено`);
      reload();
    } catch (e) {
      toast.err(e);
    } finally {
      setBusy('');
    }
  };
  // Удаление контейнера; запущенный удаляется принудительно (force), о чём пользователя предупредило окно подтверждения.
  const remove = async (c) => {
    try {
      await api.removeContainer(c.id, c.state === 'running');
      toast.ok(`Контейнер ${c.name} удалён`);
      reload();
    } catch (e) {
      toast.err(e);
    }
  };

  return (
    <>
      <PageHead title="Контейнеры">
        <button className="btn" onClick={reload}>Обновить</button>
        <button className="btn primary" onClick={() => setShowRun(true)}>Запустить контейнер</button>
      </PageHead>
      {/* Панель поиска, фильтра и сортировки. */}
      <div className="toolbar">
        <input placeholder="Поиск по имени, образу, ID" value={q} onChange={(e) => setQ(e.target.value)} />
        <select value={filter} onChange={(e) => setFilter(e.target.value)}>
          <option value="all">Все</option><option value="running">Запущенные</option><option value="stopped">Остановленные</option>
        </select>
        <select value={sort} onChange={(e) => setSort(e.target.value)}>
          <option value="name">По имени</option><option value="image">По образу</option><option value="state">По состоянию</option>
        </select>
      </div>
      <ErrorBox error={error} onRetry={reload} />
      {loading && !data ? <Spinner /> : list.length === 0 ? <Empty>Контейнеров нет.</Empty> : (
        <div className="card tablewrap">
          <table>
            <thead><tr><th>Имя</th><th>Образ</th><th>Состояние</th><th>Порты</th><th /></tr></thead>
            <tbody>
              {list.map((c) => (
                <tr key={c.id}>
                  <td><a href={`#/containers/${encodeURIComponent(c.id)}`}>{c.name}</a><div className="muted small mono">{c.id.slice(0, 12)}</div></td>
                  <td className="mono">{c.image}</td>
                  <td><StateBadge state={c.state} /><div className="muted small">{c.status}</div></td>
                  <td className="mono small">{c.ports}</td>
                  <td className="rowactions">
                    {/* Набор кнопок зависит от состояния: у запущенного — «Стоп» и «Рестарт», у остановленного — «Старт». */}
                    {c.state === 'running' ? (
                      <>
                        <button className="btn small" disabled={!!busy} onClick={() => act(c, 'stop')}>Стоп</button>
                        <button className="btn small" disabled={!!busy} onClick={() => act(c, 'restart')}>Рестарт</button>
                      </>
                    ) : (
                      <button className="btn small" disabled={!!busy} onClick={() => act(c, 'start')}>Старт</button>
                    )}
                    <button className="btn small danger" onClick={() => setConfirm(c)}>Удалить</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {/* Окно подтверждения удаления контейнера. */}
      {confirm && (
        <Confirm
          danger
          title="Удалить контейнер?"
          text={`Контейнер «${confirm.name}» будет удалён${confirm.state === 'running' ? ' принудительно (он сейчас запущен)' : ''}. Это необратимо.`}
          confirmLabel="Удалить"
          onClose={() => setConfirm(null)}
          onConfirm={() => remove(confirm)}
        />
      )}
      {showRun && <RunForm onClose={() => setShowRun(false)} onDone={() => { setShowRun(false); reload(); }} />}
    </>
  );
}

// RunForm — окно запуска контейнера: образ, имя, порты, переменные, тома, политика перезапуска.
function RunForm({ onClose, onDone }) {
  const toast = useToast();
  const [f, setF] = useState({ image: '', name: '', ports: '', env: '', volumes: '', restart: 'no' });
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  // set('поле') возвращает обработчик, который записывает значение в нужное поле формы.
  const set = (k) => (e) => setF({ ...f, [k]: e.target.value });
  // Запуск контейнера: многострочные поля разбиваем на списки, ошибку показываем прямо в окне, чтобы не потерять введённое.
  const submit = async (e) => {
    e.preventDefault();
    setBusy(true);
    setErr('');
    try {
      await api.runContainer({ image: f.image.trim(), name: f.name.trim(), ports: lines(f.ports), env: lines(f.env), volumes: lines(f.volumes), restart: f.restart });
      toast.ok('Контейнер запущен');
      onDone();
    } catch (e2) {
      setErr(e2.message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal title="Запуск контейнера" onClose={onClose}>
      <form onSubmit={submit} className="form">
        {/* Образ можно ввести вручную или выбрать из подсказок Docker Hub. */}
        <label>Образ<ImagePicker value={f.image} onChange={(v) => setF((old) => ({ ...old, image: v }))} autoFocus /></label>
        <label>Имя (необязательно)<input value={f.name} onChange={set('name')} placeholder="web" /></label>
        {/* Формат: порт_на_сервере:порт_в_контейнере, например 8080:80. */}
        <label>Порты (по одному в строке)<textarea rows={2} value={f.ports} onChange={set('ports')} placeholder="8080:80" /></label>
        <label>Переменные окружения<textarea rows={2} value={f.env} onChange={set('env')} placeholder="KEY=value" /></label>
        {/* Формат: имя_тома:/путь/в/контейнере (имя тома, а не путь на сервере). */}
        <label>Тома<textarea rows={2} value={f.volumes} onChange={set('volumes')} placeholder="mydata:/var/lib/data" /></label>
        <label>Перезапуск
          <select value={f.restart} onChange={set('restart')}>
            <option value="no">no</option><option value="always">always</option><option value="unless-stopped">unless-stopped</option><option value="on-failure">on-failure</option>
          </select>
        </label>
        {err && <div className="errorbox">{err}</div>}
        <div className="modal-footer">
          <button type="button" className="btn" onClick={onClose}>Отмена</button>
          <button className="btn primary" disabled={busy}>{busy ? 'Запуск…' : 'Запустить'}</button>
        </div>
      </form>
    </Modal>
  );
}
