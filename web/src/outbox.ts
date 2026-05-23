import type { PendingAction } from './types';
import { postAction } from './api';

const KEY = 'mobile-agents-outbox';

type Listener = () => void;
const listeners = new Set<Listener>();

export function subscribe(fn: Listener): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

function notify() {
  for (const fn of listeners) fn();
}

function load(): PendingAction[] {
  try {
    const raw = localStorage.getItem(KEY);
    return raw ? (JSON.parse(raw) as PendingAction[]) : [];
  } catch {
    return [];
  }
}

function save(items: PendingAction[]): void {
  localStorage.setItem(KEY, JSON.stringify(items));
  notify();
}

export function enqueue(action: PendingAction): void {
  const items = load();
  items.push(action);
  save(items);
}

export function listForSession(sessionId: string): PendingAction[] {
  return load().filter(a => a.session_id === sessionId);
}

export function remove(requestId: string): void {
  save(load().filter(a => a.request_id !== requestId));
}

export function updateAttempt(requestId: string, error?: string): void {
  const items = load();
  const idx = items.findIndex(a => a.request_id === requestId);
  if (idx === -1) return;
  items[idx].attempts += 1;
  items[idx].last_error = error;
  save(items);
}

let flushing = false;

// Try to send every pending action. Returns when all current items have been
// attempted (successes removed, failures kept with last_error updated).
export async function flush(): Promise<void> {
  if (flushing) return;
  flushing = true;
  try {
    const items = load();
    for (const item of items) {
      try {
        const res = await postAction(item);
        if (res.status === 'error') {
          updateAttempt(item.request_id, res.error);
        } else {
          remove(item.request_id);
        }
      } catch (e: unknown) {
        updateAttempt(item.request_id, (e as Error).message);
      }
    }
  } finally {
    flushing = false;
  }
}
