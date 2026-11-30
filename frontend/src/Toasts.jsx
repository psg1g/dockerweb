// Всплывающие уведомления («Контейнер запущен», «Ошибка…»). useToast() даёт функции ok() и err().
import React, { createContext, useCallback, useContext, useState } from 'react';

const Ctx = createContext({ push: () => {} });
export const useToast = () => useContext(Ctx);

export function ToastProvider({ children }) {
  const [items, setItems] = useState([]);
  const push = useCallback((kind, text) => {
    const id = Math.random().toString(36).slice(2);
    setItems((l) => [...l, { id, kind, text }]);
    setTimeout(() => setItems((l) => l.filter((x) => x.id !== id)), 5000);
  }, []);
  const value = {
    ok: (t) => push('ok', t),
    err: (e) => push('err', typeof e === 'string' ? e : e.message),
  };
  return (
    <Ctx.Provider value={value}>
      {children}
      <div className="toasts" role="status" aria-live="polite">
        {items.map((t) => (
          <div key={t.id} className={`toast ${t.kind}`}>
            {t.text}
          </div>
        ))}
      </div>
    </Ctx.Provider>
  );
}
