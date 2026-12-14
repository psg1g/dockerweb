// Развёртывание проекта «одной кнопкой»: выбираете архив/файл (или git-ссылку), бэкенд по SSH
// кладёт проект на сервер, собирает образ и запускает контейнер; ход выполнения идёт в консоль.
import React, { useEffect, useRef, useState } from 'react';
import { api } from '../api.js';
import { usePolling } from '../hooks.js';
import { useToast } from '../Toasts.jsx';
import { Empty, PageHead, fmtTime } from '../components/ui.jsx';

// lines — превращает многострочное поле формы в список непустых строк.
const lines = (s) => s.split('\n').map((x) => x.trim()).filter(Boolean);

// Из имени файла делаем допустимое имя развёртывания: app-Main.zip → app-main.
const nameFromFile = (fn) => fn.replace(/\.(zip|tar\.gz|tgz|tar)$/i, '').toLowerCase().replace(/[^a-z0-9_.-]+/g, '-').replace(/^[^a-z0-9]+/, '').slice(0, 63);

// Начальные значения формы; replace: true — заменять контейнер с таким же именем.
const emptyForm = { name: '', gitUrl: '', gitBranch: '', ports: '', env: '', volumes: '', restart: 'no', replace: true };

// Deploy — страница «Развёртывание»: выбор проекта (файл или git), параметры, консоль хода выполнения и история.
export default function Deploy() {
  const toast = useToast();
  const [source, setSource] = useState('upload'); // upload | git
  const [file, setFile] = useState(null);
  const [f, setF] = useState(emptyForm);
  const [running, setRunning] = useState(false);
  const [raw, setRaw] = useState('');            // весь вывод вместе со служебными строками «::…»
  const [error, setError] = useState('');
  const [result, setResult] = useState(null);
  // Ссылка на окно консоли — нужна, чтобы прокручивать его вниз.
  const consoleRef = useRef(null);
  // Последние пять развёртываний берём из журнала (действие deploy); сами не обновляем — только после завершения.
  const history = usePolling(() => api.journal({ action: 'deploy', perPage: 5 }), 0);

  // set('поле') возвращает обработчик, который записывает значение в нужное поле формы.
  const set = (k) => (e) => setF({ ...f, [k]: e.target.value });

  // Прокручиваем консоль вниз при появлении новых строк.
  useEffect(() => {
    if (consoleRef.current) consoleRef.current.scrollTop = consoleRef.current.scrollHeight;
  }, [raw]);

  // Выбор файла: если имя ещё не введено, подставляем его из имени файла.
  const pickFile = (e) => {
    const fl = e.target.files[0] || null;
    setFile(fl);
    if (fl && !f.name) setF({ ...f, name: nameFromFile(fl.name) });
  };

  // Отправка проекта: собираем форму multipart и читаем ответ потоком, обновляя консоль по мере поступления текста.
  const submit = async (e) => {
    e.preventDefault();
    if (source === 'upload' && !file) {
      setError('Выберите файл проекта.');
      return;
    }
    setRunning(true);
    setError('');
    setResult(null);
    setRaw('');
    // FormData позволяет отправить файл и поля одним запросом.
    const form = new FormData();
    form.append('name', f.name.trim());
    form.append('source', source);
    if (source === 'upload') form.append('file', file);
    else {
      form.append('gitUrl', f.gitUrl.trim());
      form.append('gitBranch', f.gitBranch.trim());
    }
    form.append('ports', lines(f.ports).join('\n'));
    form.append('env', lines(f.env).join('\n'));
    form.append('volumes', lines(f.volumes).join('\n'));
    form.append('restart', f.restart);
    form.append('replace', String(f.replace));

    let text = '';
    try {
      await api.deploy(form, (chunk) => {
        text += chunk;
        setRaw(text);
      });
      // Итог приходит последней строкой: «::result {json}» — успех, «::error текст» — ошибка.
      const res = text.split('\n').find((l) => l.startsWith('::result '));
      const fail = text.split('\n').find((l) => l.startsWith('::error '));
      if (fail) setError(fail.slice(8));
      else if (res) {
        setResult(JSON.parse(res.slice(9)));
        toast.ok('Развёртывание завершено');
      } else setError('Соединение прервано до завершения развёртывания.');
    } catch (er) {
      setError(er.message);
    // В любом случае снимаем блокировку кнопки и обновляем историю развёртываний.
    } finally {
      setRunning(false);
      history.reload();
    }
  };

  // В консоль не выводим служебные строки.
  const shown = raw.split('\n').filter((l) => !l.startsWith('::')).join('\n');

  return (
    <>
      <PageHead title="Развёртывание" />
      <p className="muted">
        Проект копируется на сервер по SSH (как <span className="mono">scp</span>), затем собирается и запускается:
        если в корне есть <span className="mono">docker-compose.yml</span> — <span className="mono">docker compose up -d --build</span>,
        иначе по <span className="mono">Dockerfile</span> — <span className="mono">docker build</span> и <span className="mono">docker run</span>.
      </p>

      {/* Форма развёртывания: источник проекта, имя и параметры запуска. */}
      <form className="card form" onSubmit={submit}>
        <div className="tabs">
          <button type="button" className={source === 'upload' ? 'on' : ''} onClick={() => setSource('upload')}>Файл с компьютера</button>
          <button type="button" className={source === 'git' ? 'on' : ''} onClick={() => setSource('git')}>Git-репозиторий</button>
        </div>

        {/* Источник проекта: файл с компьютера или публичный git-репозиторий. */}
        {source === 'upload' ? (
          <label>Проект (.zip, .tar.gz, .tgz, .tar, либо Dockerfile / docker-compose.yml)
            <input type="file" onChange={pickFile} />
          </label>
        ) : (
          <div className="grid2">
            <label>Адрес репозитория (https, публичный)
              <input value={f.gitUrl} onChange={set('gitUrl')} placeholder="https://github.com/user/repo.git" required />
            </label>
            <label>Ветка или тег (необязательно)
              <input value={f.gitBranch} onChange={set('gitBranch')} placeholder="main" />
            </label>
          </div>
        )}

        <div className="grid2">
          <label>Имя (контейнер, образ и папка на сервере)
            <input value={f.name} onChange={set('name')} placeholder="myapp" pattern="[a-z0-9][a-z0-9_.\-]{0,62}" title="строчные латинские буквы, цифры, . _ -" required />
          </label>
          <label>Перезапуск
            <select value={f.restart} onChange={set('restart')}>
              <option value="no">no</option><option value="always">always</option><option value="unless-stopped">unless-stopped</option><option value="on-failure">on-failure</option>
            </select>
          </label>
        </div>
        <div className="grid2">
          <label>Порты (по одному в строке)<textarea rows={2} value={f.ports} onChange={set('ports')} placeholder="8080:80" /></label>
          <label>Переменные окружения<textarea rows={2} value={f.env} onChange={set('env')} placeholder="KEY=value" /></label>
        </div>
        <label>Тома<textarea rows={2} value={f.volumes} onChange={set('volumes')} placeholder="mydata:/var/lib/data" /></label>
        <p className="muted small">Порты, переменные и тома применяются к проектам с Dockerfile. Для docker-compose их задают в самом yml-файле.</p>
        <label className="checkrow"><input type="checkbox" checked={f.replace} onChange={(e) => setF({ ...f, replace: e.target.checked })} />
          Заменить существующий контейнер с таким именем (старый удаляется только после успешной сборки)</label>

        <div>
          <button className="btn primary" disabled={running}>{running ? 'Идёт развёртывание…' : 'Развернуть'}</button>
        </div>
      </form>

      {/* Консоль появляется при запуске и остаётся после завершения, чтобы можно было прочитать вывод. */}
      {(running || raw) && (
        <div className="card">
          <h3>Ход выполнения</h3>
          <pre className="console" ref={consoleRef}>{shown || 'Подключение…'}</pre>
          {error && <div className="errorbox" style={{ marginTop: 12 }}>Не удалось: {error}</div>}
          {result && (
            <p style={{ marginTop: 12 }}>
              <span className="badge ok">готово</span>{' '}
              {result.mode === 'compose' ? 'Проект запущен через docker compose.' : <>Контейнер <a href={`#/containers/${encodeURIComponent(result.container)}`}>{result.container}</a> запущен.</>}{' '}
              <span className="muted small">Папка на сервере: <span className="mono">{result.dir}</span></span>
            </p>
          )}
        </div>
      )}
      {error && !raw && <div className="errorbox">{error}</div>}

      {/* История: когда и что разворачивали и чем закончилось (из журнала в базе данных). */}
      <h3>Последние развёртывания</h3>
      {!history.data || history.data.items.length === 0 ? <Empty>Развёртываний пока не было.</Empty> : (
        <div className="card tablewrap">
          <table>
            <thead><tr><th>Время</th><th>Проект</th><th>Результат</th></tr></thead>
            <tbody>
              {history.data.items.map((e, i) => (
                <tr key={`${e.time}-${i}`}>
                  <td className="small">{fmtTime(e.time)}</td><td className="mono">{e.object}</td>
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
