import { fetchEvents } from './api';
import { flush as flushOutbox } from './outbox';
import type { Event, SessionState } from './types';

type OnUpdate = (events: Event[], state: SessionState, cursor: number) => void;

export class Poller {
  private sessionId: string;
  private onUpdate: OnUpdate;
  private cursor = 0;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private stopped = false;
  private failureCount = 0;
  private onStatusChange?: (status: PollerStatus) => void;
  private currentStatus: PollerStatus = { online: true, lastSyncAt: null };

  constructor(sessionId: string, onUpdate: OnUpdate, onStatusChange?: (s: PollerStatus) => void) {
    this.sessionId = sessionId;
    this.onUpdate = onUpdate;
    this.onStatusChange = onStatusChange;
  }

  start(initialCursor = 0) {
    this.cursor = initialCursor;
    this.stopped = false;
    void this.tick();
  }

  stop() {
    this.stopped = true;
    if (this.timer) {
      clearTimeout(this.timer);
      this.timer = null;
    }
  }

  // Force an immediate poll (e.g. right after the user sent a message).
  pokeSoon(ms = 100) {
    if (this.timer) clearTimeout(this.timer);
    this.timer = setTimeout(() => void this.tick(), ms);
  }

  private async tick() {
    if (this.stopped) return;

    // Skip when the tab/PWA is hidden — save battery.
    if (typeof document !== 'undefined' && document.hidden) {
      this.schedule(5000);
      return;
    }

    let nextDelay = 15000;
    try {
      // Always try to flush the outbox first.
      await flushOutbox();

      const res = await fetchEvents(this.sessionId, this.cursor);
      this.failureCount = 0;
      this.cursor = res.cursor;
      this.setStatus({ online: true, lastSyncAt: Date.now() });
      this.onUpdate(res.events, res.state, res.cursor);

      nextDelay = res.state.next_poll_hint_ms || 15000;
      if (res.state.has_more) {
        // We're catching up — page through fast.
        nextDelay = 100;
      }
    } catch (e: unknown) {
      this.failureCount += 1;
      this.setStatus({ online: false, lastSyncAt: this.currentStatus.lastSyncAt, lastError: (e as Error).message });
      // Exponential backoff with cap.
      nextDelay = Math.min(30000, 1000 * Math.pow(2, this.failureCount - 1));
      // Add jitter.
      nextDelay += Math.random() * 500;
    }

    this.schedule(nextDelay);
  }

  private schedule(ms: number) {
    if (this.stopped) return;
    if (this.timer) clearTimeout(this.timer);
    this.timer = setTimeout(() => void this.tick(), ms);
  }

  private setStatus(s: PollerStatus) {
    this.currentStatus = s;
    this.onStatusChange?.(s);
  }
}

export interface PollerStatus {
  online: boolean;
  lastSyncAt: number | null;
  lastError?: string;
}

// Smaller helper: poll the sessions list (home screen) at a slow cadence.
export class ListPoller {
  private timer: ReturnType<typeof setTimeout> | null = null;
  private stopped = false;
  private intervalMs: number;
  private onTick: () => void;

  constructor(onTick: () => void, intervalMs = 5000) {
    this.onTick = onTick;
    this.intervalMs = intervalMs;
  }

  start() {
    this.stopped = false;
    this.schedule(0);
  }

  stop() {
    this.stopped = true;
    if (this.timer) {
      clearTimeout(this.timer);
      this.timer = null;
    }
  }

  private schedule(ms: number) {
    if (this.stopped) return;
    if (this.timer) clearTimeout(this.timer);
    this.timer = setTimeout(async () => {
      if (this.stopped) return;
      if (typeof document !== 'undefined' && document.hidden) {
        this.schedule(this.intervalMs);
        return;
      }
      try {
        this.onTick();
      } catch {
        // Caller handles its own errors.
      }
      this.schedule(this.intervalMs);
    }, ms);
  }
}
