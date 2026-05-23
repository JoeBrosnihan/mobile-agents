import { useEffect, useState } from 'preact/hooks';
import { SessionsPage } from './pages/sessions';
import { SessionPage } from './pages/session';

interface Route {
  page: 'sessions' | 'session';
  sessionId?: string;
}

function parseHash(): Route {
  const h = window.location.hash.replace(/^#/, '');
  const m = h.match(/^\/sessions\/([^/]+)$/);
  if (m) return { page: 'session', sessionId: m[1] };
  return { page: 'sessions' };
}

export function App() {
  const [route, setRoute] = useState<Route>(parseHash());

  useEffect(() => {
    const onHash = () => setRoute(parseHash());
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);

  if (route.page === 'session' && route.sessionId) {
    return <SessionPage sessionId={route.sessionId} />;
  }
  return <SessionsPage />;
}

export function navigate(hash: string) {
  window.location.hash = hash;
}
