// Страница входа: хост, порт, пользователь, пароль или приватный ключ.
// Если сервер новый — показывает отпечаток его SSH-ключа и просит подтвердить (защита от подмены).
// В localStorage запоминаются только адреса недавних серверов, пароли и ключи — никогда.
import React, { useEffect, useState } from 'react';
import { api } from '../api.js';
import { Modal } from '../components/ui.jsx';

// KEY — ключ localStorage для списка недавних серверов (только адрес и логин, без паролей и ключей).
const KEY = 'dm_saved_hosts';

// loadSaved — читает список недавних серверов; при ошибке хранилища возвращает пустой список.
function loadSaved() {
  try {
    return JSON.parse(localStorage.getItem(KEY)) || [];
  } catch {
    return [];
  }
}
// Сохраняем только адрес и имя пользователя — никогда пароли и ключи.
function saveHost(h) {
  try {
    const l = loadSaved().filter((x) => !(x.host === h.host && x.port === h.port && x.username === h.username));
    localStorage.setItem(KEY, JSON.stringify([h, ...l].slice(0, 8)));
  } catch {
    /* localStorage может быть недоступен */
  }
}

// Connect — страница входа: адрес, порт, логин и пароль или приватный ключ; показывает окно подтверждения отпечатка ключа сервера.
export default function Connect({ onConnected }) {
  // Все поля формы входа в одном объекте; пароль и ключ живут только в памяти страницы и уходят лишь на сервер при входе.
  const [f, setF] = useState({ host: '', port: '22', username: '', authType: 'password', password: '', privateKey: '', passphrase: '' });
  // Недавние серверы (адрес, порт, логин) — для быстрого заполнения формы; секретов здесь нет.
  const [saved, setSaved] = useState(loadSaved);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  // Показывать ли поле парольной фразы: включается вручную или когда сервер ответил «ключ зашифрован».
  const [needPass, setNeedPass] = useState(false);
  // Данные окна с отпечатком ключа сервера (null — окна нет).
  const [hostKey, setHostKey] = useState(null);

  // При открытии страницы перечитываем список недавних серверов.
  useEffect(() => setSaved(loadSaved()), []);
  // set('поле') возвращает обработчик, который записывает значение в нужное поле формы.
  const set = (k) => (e) => setF({ ...f, [k]: e.target.value });

  // Вход. trust — отпечаток ключа, который пользователь только что подтвердил (при первом входе его нет).
  const submit = async (trust) => {
    setBusy(true);
    setError('');
    try {
      const res = await api.connect({
        host: f.host.trim(),
        port: Number(f.port) || 22,
        username: f.username.trim(),
        authType: f.authType,
        // Отправляем только данные выбранного способа входа; остальное обнуляем.
        password: f.authType === 'password' ? f.password : '',
        privateKey: f.authType === 'key' ? f.privateKey : '',
        passphrase: f.authType === 'key' ? f.passphrase : '',
        trustFingerprint: trust || '',
      });
      // После успешного входа запоминаем адрес и логин (но не пароль и не ключ).
      saveHost({ host: f.host.trim(), port: Number(f.port) || 22, username: f.username.trim() });
      const s = await api.session();
      onConnected({ ...s, dockerInfo: res.docker });
    } catch (e) {
      // Сервер ещё не знаком или его ключ изменился — вместо ошибки показываем окно с отпечатком; прочие ошибки — текстом под формой.
      if (e.code === 'host_key_unknown' || e.code === 'host_key_changed') setHostKey({ ...e.details, code: e.code });
      else {
        if (e.code === 'passphrase_required') setNeedPass(true);
        setError(e.message);
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="center">
      <form
        className="card connect"
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        <h1>Remote Docker Manager</h1>
        <p className="muted">Подключение к Docker-хосту по SSH. Данные для входа хранятся только в памяти сервера на время сеанса.</p>

        {/* Недавние серверы в виде кнопок: щелчок подставляет адрес, порт и логин. */}
        {saved.length > 0 && (
          <div className="chips">
            {saved.map((h) => (
              <button
                type="button"
                key={`${h.username}@${h.host}:${h.port}`}
                className="chip"
                onClick={() => setF({ ...f, host: h.host, port: String(h.port), username: h.username })}
              >
                {h.username}@{h.host}:{h.port}
              </button>
            ))}
          </div>
        )}

        <div className="row">
          <label className="grow">Хост<input value={f.host} onChange={set('host')} placeholder="192.168.1.10" required autoFocus /></label>
          <label className="port">Порт<input value={f.port} onChange={set('port')} inputMode="numeric" required /></label>
        </div>
        <label>Пользователь<input value={f.username} onChange={set('username')} placeholder="root" required autoComplete="username" /></label>

        {/* Переключатель способа входа: пароль или приватный ключ. */}
        <div className="tabs">
          <button type="button" className={f.authType === 'password' ? 'on' : ''} onClick={() => setF({ ...f, authType: 'password' })}>Пароль</button>
          <button type="button" className={f.authType === 'key' ? 'on' : ''} onClick={() => setF({ ...f, authType: 'key' })}>Приватный ключ</button>
        </div>

        {/* Поля зависят от способа входа: пароль или ключ (с необязательной парольной фразой). */}
        {f.authType === 'password' ? (
          <label>Пароль<input type="password" value={f.password} onChange={set('password')} autoComplete="current-password" required /></label>
        ) : (
          <>
            <label>Приватный ключ (PEM / OpenSSH)<textarea rows={5} value={f.privateKey} onChange={set('privateKey')} placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" required spellCheck={false} /></label>
            {(needPass || f.passphrase) && (
              <label>Парольная фраза ключа<input type="password" value={f.passphrase} onChange={set('passphrase')} autoComplete="off" /></label>
            )}
            {!needPass && !f.passphrase && (
              <button type="button" className="link" onClick={() => setNeedPass(true)}>У ключа есть парольная фраза</button>
            )}
          </>
        )}

        {error && <div className="errorbox">{error}</div>}
        <button className="btn primary wide" disabled={busy}>{busy ? 'Подключение…' : 'Подключиться'}</button>
      </form>

      {/* Окно подтверждения отпечатка. Новый сервер — можно доверять; ключ изменился — подключение запрещено (возможна подмена). */}
      {hostKey && (
        <Modal
          title={hostKey.code === 'host_key_changed' ? 'Ключ сервера изменился!' : 'Новый сервер'}
          onClose={() => setHostKey(null)}
          footer={
            hostKey.code === 'host_key_changed' ? (
              <button className="btn" onClick={() => setHostKey(null)}>Закрыть</button>
            ) : (
              <>
                <button className="btn" onClick={() => setHostKey(null)}>Отмена</button>
                <button
                  className="btn primary"
                  onClick={() => {
                    const fp = hostKey.fingerprint;
                    setHostKey(null);
                    submit(fp);
                  }}
                >
                  Доверять и подключиться
                </button>
              </>
            )
          }
        >
          {hostKey.code === 'host_key_changed' ? (
            <p className="warn-text">
              Отпечаток ключа сервера не совпадает с сохранённым. Это может быть подмена сервера (атака «человек посередине»).
              Подключение заблокировано. Если ключ сменили намеренно — удалите запись из файла known_hosts.json на сервере.
            </p>
          ) : (
            <p>Сервер ещё не известен. Сверьте отпечаток с тем, что показывает сам сервер (<span className="mono">ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</span>).</p>
          )}
          <dl className="kv">
            <dt>Тип</dt><dd className="mono">{hostKey.keyType}</dd>
            <dt>Отпечаток</dt><dd className="mono">{hostKey.fingerprint}</dd>
            {hostKey.expected && (<><dt>Ожидался</dt><dd className="mono">{hostKey.expected}</dd></>)}
          </dl>
        </Modal>
      )}
    </div>
  );
}
