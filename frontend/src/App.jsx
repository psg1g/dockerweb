// Корневой компонент. Проверяет, есть ли активный SSH-сеанс: если нет — показывает
// страницу подключения, если есть — боковое меню и нужную страницу по адресу (#/containers и т.д.).
// Если сервер отвечает 401, пользователя автоматически возвращает на экран входа.
import React, { useCallback, useEffect, useState } from 'react';
import { api, setUnauthorizedHandler } from './api.js';
import { navigate, useHashRoute } from './hooks.js';
import { ToastProvider, useToast } from './Toasts.jsx';
import { Spinner } from './components/ui.jsx';
import Connect from './pages/Connect.jsx';
import Dashboard from './pages/Dashboard.jsx';
import Containers from './pages/Containers.jsx';
import ContainerDetail from './pages/ContainerDetail.jsx';
import Images from './pages/Images.jsx';
import Volumes from './pages/Volumes.jsx';
import Tunnels from './pages/Tunnels.jsx';
import Journal from './pages/Journal.jsx';
import Deploy from './pages/Deploy.jsx';

// NAV — пункты бокового меню: адрес (после #) и подпись.
const NAV = [
  ['/', 'Обзор'],
  ['/containers', 'Контейнеры'],
  ['/deploy', 'Развёртывание'],
  ['/images', 'Образы'],
  ['/volumes', 'Тома'],
  ['/tunnels', 'Туннели'],
  ['/journal', 'Журнал'],
];

// Shell — основная оболочка: проверяет сеанс, показывает страницу входа или меню со страницей по адресу.
function Shell() {
  const route = useHashRoute();
  const toast = useToast();
  const [session, setSession] = useState(undefined); // undefined — ещё проверяем

  const refresh = useCallback(async () => {
    try {
      const s = await api.session();
      setSession(s.connected ? s : null);
    } catch {
      setSession(null);
    }
  }, []);

  useEffect(() => {
    setUnauthorizedHandler(() => {
      setSession(null);
      navigate('/connect');
    });
    refresh();
  }, [refresh]);

  if (session === undefined) return <div className="center"><Spinner /></div>;

  if (!session) {
    return (
      <Connect
        onConnected={(s) => {
          setSession(s);
          navigate('/');
        }}
      />
    );
  }

  const disconnect = async () => {
    try {
      await api.disconnect();
    } catch (e) {
      toast.err(e);
    }
    setSession(null);
    navigate('/connect');
  };

  let page;
  const m = route.match(/^\/containers\/(.+)$/);
  if (m) page = <ContainerDetail id={decodeURIComponent(m[1])} />;
  else if (route === '/containers') page = <Containers />;
  else if (route === '/deploy') page = <Deploy />;
  else if (route === '/images') page = <Images />;
  else if (route === '/volumes') page = <Volumes />;
  else if (route === '/tunnels') page = <Tunnels />;
  else if (route === '/journal') page = <Journal />;
  else if (route === '/' || route === '/connect') page = <Dashboard />;
  else page = <div className="empty">Страница не найдена. <a href="#/">На главную</a></div>;

  return (
    <div className="layout">
      <aside className="sidebar">
        <div className="brand">Docker Manager</div>
        <nav>
          {NAV.map(([to, label]) => (
            <a key={to} href={`#${to}`} className={route === to || (to !== '/' && route.startsWith(to)) ? 'active' : ''}>
              {label}
            </a>
          ))}
        </nav>
        <div className="session">
          <div className={`dot ${session.state || 'connected'}`} />
          <div>
            <div className="mono">{session.username}@{session.host}:{session.port}</div>
            <div className="muted small">{session.state === 'reconnecting' ? 'переподключение…' : 'соединение активно'}</div>
          </div>
          <button className="btn small" onClick={disconnect}>Выйти</button>
        </div>
      </aside>
      <main className="content">{page}</main>
    </div>
  );
}

// App — корень приложения: подключает уведомления и оболочку.
export default function App() {
  return (
    <ToastProvider>
      <Shell />
    </ToastProvider>
  );
}
