// Поле ввода образа с поиском по Docker Hub.
// Пользователь печатает часть названия — через 0,4 с уходит запрос на бэкенд
// (docker search на сервере), под полем появляется список; клик подставляет имя образа.
import React, { useEffect, useRef, useState } from 'react';
import { api } from '../api.js';

// ImagePicker — поле имени образа с подсказками из Docker Hub: после паузы ввода запрашивает /api/images/search и показывает список для выбора.
export default function ImagePicker({ value, onChange, placeholder = 'nginx:alpine', autoFocus }) {
  const [items, setItems] = useState([]);
  const [open, setOpen] = useState(false);
  const [state, setState] = useState('idle'); // idle | loading | done | error
  const [err, setErr] = useState('');
  const box = useRef(null);
  const reqId = useRef(0); // чтобы устаревший ответ не затёр свежий

  // Ищем по имени без тега (всё после «:» — это тег, его не ищем).
  const term = value.trim().split(':')[0];
  const searchable = /^[a-zA-Z0-9][a-zA-Z0-9_./-]*$/.test(term) && term.length >= 2;

  useEffect(() => {
    if (!open || !searchable) {
      setState('idle');
      return undefined;
    }
    setState('loading');
    const id = ++reqId.current;
    const t = setTimeout(async () => {
      try {
        const r = await api.searchImages(term);
        if (id !== reqId.current) return;
        setItems(r);
        setState('done');
      } catch (e) {
        if (id !== reqId.current) return;
        setErr(e.message);
        setState('error');
      }
    }, 400);
    return () => clearTimeout(t);
  }, [term, open, searchable]);

  // Закрываем список по клику вне поля.
  useEffect(() => {
    const h = (e) => box.current && !box.current.contains(e.target) && setOpen(false);
    document.addEventListener('mousedown', h);
    return () => document.removeEventListener('mousedown', h);
  }, []);

  const pick = (name) => {
    onChange(name);
    setOpen(false);
  };

  return (
    <div className="picker" ref={box}>
      <input value={value} onChange={(e) => { onChange(e.target.value); setOpen(true); }} onFocus={() => setOpen(true)} placeholder={placeholder} required autoFocus={autoFocus} autoComplete="off" />
      {open && searchable && (
        <div className="picker-list card">
          {state === 'loading' && <div className="muted small">Поиск в Docker Hub…</div>}
          {state === 'error' && <div className="warn-text small">Поиск не удался: {err}</div>}
          {state === 'done' && items.length === 0 && <div className="muted small">Ничего не найдено. Можно ввести имя вручную.</div>}
          {state === 'done' && items.map((i) => (
            <button type="button" key={i.name} className="picker-item" onClick={() => pick(i.name)}>
              <span className="mono">{i.name}</span>
              {i.official && <span className="badge ok">official</span>}
              <span className="muted small">★ {i.stars}</span>
              {i.description && <span className="muted small picker-desc">{i.description}</span>}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
