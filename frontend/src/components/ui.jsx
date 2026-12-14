// Мелкие переиспользуемые элементы интерфейса: модальное окно, подтверждение опасных
// действий, цветной бейдж состояния, индикатор загрузки, блок ошибки, форматирование размеров и дат.
import React, { useEffect } from 'react';

// Modal — модальное окно: заголовок, содержимое и кнопки внизу; закрывается по клику на фон или по Esc.
export function Modal({ title, onClose, children, footer }) {
  useEffect(() => {
    const on = (e) => e.key === 'Escape' && onClose();
    window.addEventListener('keydown', on);
    return () => window.removeEventListener('keydown', on);
  }, [onClose]);
  return (
    <div className="backdrop" onMouseDown={onClose}>
      <div className="modal" role="dialog" aria-modal="true" aria-label={title} onMouseDown={(e) => e.stopPropagation()}>
        <h3>{title}</h3>
        <div className="modal-body">{children}</div>
        {footer && <div className="modal-footer">{footer}</div>}
      </div>
    </div>
  );
}

// Confirm — окно подтверждения опасного действия (удаление, остановка): текст, кнопка подтверждения и «Отмена».
export function Confirm({ title, text, danger, confirmLabel = 'Подтвердить', onConfirm, onClose }) {
  return (
    <Modal
      title={title}
      onClose={onClose}
      footer={
        <>
          <button className="btn" onClick={onClose}>Отмена</button>
          <button
            className={`btn ${danger ? 'danger' : 'primary'}`}
            onClick={() => {
              onClose();
              onConfirm();
            }}
          >
            {confirmLabel}
          </button>
        </>
      }
    >
      <p>{text}</p>
    </Modal>
  );
}

// StateBadge — цветной значок состояния контейнера (запущен, остановлен, пауза и т. д.).
export function StateBadge({ state }) {
  const map = { running: 'ok', paused: 'warn', restarting: 'warn', exited: 'off', created: 'off', dead: 'bad' };
  return <span className={`badge ${map[state] || 'off'}`}>{state}</span>;
}

// Spinner — индикатор загрузки.
export function Spinner() {
  return <div className="spinner" aria-label="Загрузка" />;
}

// Empty — надпись для пустых списков («Контейнеров нет» и т. п.).
export function Empty({ children }) {
  return <div className="empty">{children}</div>;
}

// ErrorBox — блок с текстом ошибки и кнопкой «Повторить».
export function ErrorBox({ error, onRetry }) {
  if (!error) return null;
  return (
    <div className="errorbox">
      <span>{error.message}</span>
      {onRetry && <button className="btn small" onClick={onRetry}>Повторить</button>}
    </div>
  );
}

// PageHead — заголовок страницы; справа можно разместить кнопки (children).
export function PageHead({ title, children }) {
  return (
    <div className="pagehead">
      <h2>{title}</h2>
      <div className="actions">{children}</div>
    </div>
  );
}

// fmtBytes — переводит байты в читаемый вид: 1536 → «1.5 КБ».
export function fmtBytes(n) {
  if (!n) return '0 Б';
  const u = ['Б', 'КБ', 'МБ', 'ГБ', 'ТБ'];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(i ? 1 : 0)} ${u[i]}`;
}

// fmtTime — выводит дату и время из ISO-строки в российском формате.
export function fmtTime(s) {
  if (!s) return '';
  return new Date(s).toLocaleString('ru-RU');
}
