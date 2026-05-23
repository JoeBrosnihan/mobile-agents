import { useEffect, useRef, useState } from 'preact/hooks';
import { uuid } from '../api';
import { Poller, type PollerStatus } from '../poller';
import { enqueue, flush as flushOutbox, listForSession, subscribe as subscribeOutbox } from '../outbox';
import { navigate } from '../app';
import type { Event, PendingAction, SessionState } from '../types';

export function SessionPage({ sessionId }: { sessionId: string }) {
  const [events, setEvents] = useState<Event[]>([]);
  const [state, setState] = useState<SessionState>({
    agent_busy: false,
    queued_message: '',
    next_poll_hint_ms: 15000,
    has_more: false,
  });
  const [status, setStatus] = useState<PollerStatus>({ online: true, lastSyncAt: null });
  const [pending, setPending] = useState<PendingAction[]>(() => listForSession(sessionId));
  const [input, setInput] = useState('');
  const pollerRef = useRef<Poller | null>(null);
  const transcriptRef = useRef<HTMLDivElement | null>(null);

  // Polling lifecycle.
  useEffect(() => {
    const poller = new Poller(
      sessionId,
      (newEvents, newState) => {
        if (newEvents.length > 0) {
          setEvents(prev => prev.concat(newEvents));
        }
        setState(newState);
      },
      setStatus,
    );
    poller.start(0);
    pollerRef.current = poller;
    return () => poller.stop();
  }, [sessionId]);

  // Outbox subscription.
  useEffect(() => {
    return subscribeOutbox(() => setPending(listForSession(sessionId)));
  }, [sessionId]);

  // Re-render every 5s so "last synced" timestamps stay fresh.
  const [, setTick] = useState(0);
  useEffect(() => {
    const t = setInterval(() => setTick(x => x + 1), 5000);
    return () => clearInterval(t);
  }, []);

  // Auto-scroll to bottom when events arrive.
  useEffect(() => {
    const el = transcriptRef.current;
    if (!el) return;
    el.scrollTop = el.scrollHeight;
  }, [events.length, pending.length]);

  function doAction(kind: PendingAction['kind'], payload?: unknown) {
    const action: PendingAction = {
      request_id: uuid(),
      session_id: sessionId,
      kind,
      payload,
      attempts: 0,
    };
    enqueue(action);
    void flushOutbox().then(() => pollerRef.current?.pokeSoon(200));
  }

  function onSend() {
    const text = input.trim();
    if (!text) return;
    setInput('');
    doAction('send', { text });
  }

  function onStop() {
    doAction('interrupt');
  }

  function onDoItNow() {
    doAction('do_it_now');
  }

  function onCancelQueue() {
    // Demote the queued text back into the input box.
    if (state.queued_message) {
      setInput(prev => (prev ? prev + '\n\n' + state.queued_message : state.queued_message));
    }
    doAction('cancel_queue');
  }

  const trimmedInput = input.trim();
  const sendMode = trimmedInput.length > 0;

  return (
    <div class="page session-page">
      <header class="topbar">
        <button class="back" onClick={() => navigate('#/')}>‹</button>
        <h1 title={sessionId}>Session</h1>
        <span class={`status-dot ${status.online ? 'on' : 'off'}`} />
      </header>

      <div class="sync-line">
        {status.online ? (
          status.lastSyncAt ? `synced ${ago(status.lastSyncAt)}` : 'syncing…'
        ) : (
          <span class="error-text">offline — retrying</span>
        )}
        {state.agent_busy && <span class="working"> · agent working</span>}
      </div>

      <div class="transcript" ref={transcriptRef}>
        {events.length === 0 && <div class="empty">No messages yet.</div>}
        {events.map(e => <EventView key={e.id} ev={e} />)}
        {pending.filter(p => p.kind === 'send').map(p => (
          <div key={p.request_id} class="msg user pending">
            <div class="msg-meta">
              {p.last_error ? `failed: ${p.last_error}` : 'sending…'}
            </div>
            <div class="msg-body">{(p.payload as { text: string })?.text ?? ''}</div>
          </div>
        ))}
      </div>

      {state.queued_message && (
        <div class="queue-card">
          <div class="queue-label">Queued · runs after current turn</div>
          <div class="queue-text">{state.queued_message}</div>
          <div class="queue-actions">
            <button onClick={onDoItNow} class="primary">Do it now</button>
            <button onClick={onCancelQueue}>Cancel</button>
          </div>
        </div>
      )}

      <div class="composer">
        <textarea
          value={input}
          onInput={e => setInput((e.target as HTMLTextAreaElement).value)}
          placeholder={state.agent_busy ? 'Type to queue a message…' : 'Type a message…'}
          rows={3}
        />
        {sendMode ? (
          <button class="primary big" onClick={onSend}>
            {state.agent_busy || state.queued_message ? 'Queue' : 'Send'}
          </button>
        ) : (
          <button
            class="big danger"
            onClick={onStop}
            disabled={!state.agent_busy}
          >
            Stop
          </button>
        )}
      </div>
    </div>
  );
}

function EventView({ ev }: { ev: Event }) {
  if (ev.kind === 'user_message') {
    const text = (ev.payload as { text: string }).text;
    return (
      <div class="msg user">
        <div class="msg-meta">you · {ago(ev.created_at)}</div>
        <div class="msg-body">{text}</div>
      </div>
    );
  }
  if (ev.kind === 'assistant_turn') {
    const text = (ev.payload as { text: string }).text;
    return (
      <div class="msg agent">
        <div class="msg-meta">agent · {ago(ev.created_at)}</div>
        <div class="msg-body">{text}</div>
      </div>
    );
  }
  if (ev.kind === 'turn_ended') {
    const p = ev.payload as { status: string; error?: string };
    if (p.status === 'completed') return null;
    return (
      <div class={`turn-ended ${p.status}`}>
        turn {p.status}
        {p.error ? `: ${p.error}` : ''}
      </div>
    );
  }
  return null;
}

function ago(ms: number): string {
  const s = Math.max(0, Math.floor((Date.now() - ms) / 1000));
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}
