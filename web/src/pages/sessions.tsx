import { useEffect, useState } from 'preact/hooks';
import { listSessions, createSession } from '../api';
import { ListPoller } from '../poller';
import { navigate } from '../app';
import type { SessionSummary } from '../types';

export function SessionsPage() {
  const [sessions, setSessions] = useState<SessionSummary[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [showCreate, setShowCreate] = useState(false);

  async function reload() {
    try {
      const s = await listSessions();
      setSessions(s);
      setError(null);
    } catch (e: unknown) {
      setError((e as Error).message);
    }
  }

  useEffect(() => {
    const poller = new ListPoller(() => void reload(), 5000);
    poller.start();
    return () => poller.stop();
  }, []);

  return (
    <div class="page">
      <header class="topbar">
        <h1>Agents</h1>
        <button class="primary" onClick={() => setShowCreate(true)}>+ New</button>
      </header>

      {error && <div class="banner error">offline · {error}</div>}

      {sessions === null && <div class="empty">loading…</div>}
      {sessions !== null && sessions.length === 0 && (
        <div class="empty">No agents yet. Tap + New.</div>
      )}

      <ul class="session-list">
        {(sessions ?? []).map(s => (
          <li
            class="session-item"
            onClick={() => navigate(`#/sessions/${s.id}`)}
          >
            <div class="session-row">
              <span class="session-name">{s.name}</span>
              <span class={`badge ${s.agent_busy ? 'busy' : 'idle'}`}>
                {s.agent_busy ? 'working' : 'idle'}
              </span>
            </div>
            <div class="session-dir">{s.working_dir}</div>
            {s.queued_message && (
              <div class="session-queued">queued: {trim(s.queued_message, 60)}</div>
            )}
            <div class="session-time">{ago(s.last_activity_at)}</div>
          </li>
        ))}
      </ul>

      {showCreate && (
        <CreateModal
          onClose={() => setShowCreate(false)}
          onCreated={async () => {
            setShowCreate(false);
            await reload();
          }}
        />
      )}
    </div>
  );
}

function CreateModal({
  onClose,
  onCreated,
}: {
  onClose: () => void;
  onCreated: () => void;
}) {
  const [name, setName] = useState('');
  const [workingDir, setWorkingDir] = useState('');
  const [initialPrompt, setInitialPrompt] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await createSession({
        name: name.trim(),
        working_dir: workingDir.trim(),
        initial_prompt: initialPrompt.trim() || undefined,
      });
      onCreated();
    } catch (e: unknown) {
      setError((e as Error).message);
      setBusy(false);
    }
  }

  return (
    <div class="modal-backdrop" onClick={onClose}>
      <form class="modal" onClick={e => e.stopPropagation()} onSubmit={submit}>
        <h2>New agent</h2>
        <label>
          Name
          <input
            value={name}
            onInput={e => setName((e.target as HTMLInputElement).value)}
            placeholder="e.g. fix login bug"
            required
          />
        </label>
        <label>
          Working directory
          <input
            value={workingDir}
            onInput={e => setWorkingDir((e.target as HTMLInputElement).value)}
            placeholder="/home/joe/code/myproject"
            required
          />
        </label>
        <label>
          Initial prompt (optional)
          <textarea
            value={initialPrompt}
            onInput={e => setInitialPrompt((e.target as HTMLTextAreaElement).value)}
            rows={4}
            placeholder="leave blank to start without a turn"
          />
        </label>
        {error && <div class="error">{error}</div>}
        <div class="modal-actions">
          <button type="button" onClick={onClose} disabled={busy}>Cancel</button>
          <button type="submit" class="primary" disabled={busy}>
            {busy ? 'Creating…' : 'Create'}
          </button>
        </div>
      </form>
    </div>
  );
}

function trim(s: string, n: number): string {
  if (s.length <= n) return s;
  return s.slice(0, n - 1) + '…';
}

function ago(ms: number): string {
  const s = Math.max(0, Math.floor((Date.now() - ms) / 1000));
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}
