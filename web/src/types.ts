export type EventKind =
  | 'user_message'
  | 'assistant_turn'
  | 'turn_started'
  | 'turn_ended';

export interface Event {
  id: number;
  session_id: string;
  kind: EventKind;
  payload: Record<string, unknown>;
  created_at: number;
}

export interface SessionSummary {
  id: string;
  name: string;
  working_dir: string;
  agent_busy: boolean;
  queued_message?: string;
  last_activity_at: number;
}

export interface SessionState {
  agent_busy: boolean;
  queued_message: string;
  next_poll_hint_ms: number;
  has_more: boolean;
}

export interface EventsResponse {
  events: Event[];
  cursor: number;
  state: SessionState;
}

export type ActionKind = 'send' | 'interrupt' | 'cancel_queue' | 'do_it_now';

export interface PendingAction {
  request_id: string;
  session_id: string;
  kind: ActionKind;
  payload?: unknown;
  attempts: number;
  last_error?: string;
}
