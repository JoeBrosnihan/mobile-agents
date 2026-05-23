import type { EventsResponse, PendingAction, SessionSummary } from './types';

function uuid(): string {
  if (typeof crypto !== 'undefined' && 'randomUUID' in crypto) {
    return crypto.randomUUID();
  }
  // Fallback
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, c => {
    const r = (Math.random() * 16) | 0;
    return (c === 'x' ? r : (r & 0x3) | 0x8).toString(16);
  });
}

export { uuid };

export async function listSessions(): Promise<SessionSummary[]> {
  const r = await fetch('/api/sessions');
  if (!r.ok) throw new Error(`list sessions: ${r.status}`);
  const body = await r.json();
  return body.sessions ?? [];
}

export async function createSession(opts: {
  name: string;
  working_dir: string;
  initial_prompt?: string;
}): Promise<{ id: string }> {
  const r = await fetch('/api/sessions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(opts),
  });
  if (!r.ok) throw new Error(`create session: ${r.status}`);
  return r.json();
}

export async function fetchEvents(
  sessionId: string,
  since: number,
  limit = 200,
): Promise<EventsResponse> {
  const r = await fetch(`/api/sessions/${sessionId}/events?since=${since}&limit=${limit}`);
  if (!r.ok) throw new Error(`events: ${r.status}`);
  return r.json();
}

export async function postAction(
  action: PendingAction,
): Promise<{ status: string; duplicate?: boolean; error?: string }> {
  const r = await fetch(`/api/sessions/${action.session_id}/actions`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      request_id: action.request_id,
      kind: action.kind,
      payload: action.payload,
    }),
  });
  const body = await r.json().catch(() => ({}));
  if (!r.ok) {
    return { status: 'error', error: body.error || `http ${r.status}` };
  }
  return body;
}
