/** Loading, empty and error states, shared by every screen that loads data. */
import type { ReactNode } from 'react';
import type { Resource } from '../data/useResource';
import { dismissNotice, useNotice, useNoticeAction } from '../state/notice';
import { Icon } from './Icon';

/** Placeholder rows while a list loads. Announced once, politely. */
export function Loading({ label = 'Loading', rows = 6 }: { label?: string; rows?: number }) {
  return (
    <div className="state state-loading" role="status" aria-live="polite">
      <span className="state-sr">{label}…</span>
      {Array.from({ length: rows }, (_, i) => (
        <div className="state-row" key={i} aria-hidden="true">
          <i />
          <span>
            <b />
            <u />
          </span>
        </div>
      ))}
    </div>
  );
}

export function Empty({ title, children }: { title?: string; children: ReactNode }) {
  return (
    <div className="state state-empty">
      {title && <h2>{title}</h2>}
      <p>{children}</p>
    </div>
  );
}

export function ErrorState({ message, onRetry }: { message: string; onRetry?: () => void }) {
  return (
    <div className="state state-error" role="alert">
      <h2>Could not load this</h2>
      <p>{message}</p>
      {onRetry && (
        <button type="button" className="pill" onClick={onRetry}>
          Try again
        </button>
      )}
    </div>
  );
}

interface LoadedProps<T> {
  resource: Resource<T>;
  /** Screen-reader label of the loading state. */
  label?: string;
  rows?: number;
  children: (data: T) => ReactNode;
}

/** Render `children` once the resource is there; the loading or error state until then. */
export function Loaded<T>({ resource, label, rows, children }: LoadedProps<T>) {
  if (resource.status === 'error') return <ErrorState message={resource.error ?? ''} onRetry={resource.reload} />;
  if (resource.status === 'loading') return <Loading label={label} rows={rows} />;
  return <>{children(resource.data as T)}</>;
}

/** The one-line message at the bottom of the window. */
export function Notice() {
  const message = useNotice();
  const action = useNoticeAction();
  if (!message) return null;
  return (
    <div className="notice" role="status" aria-live="polite">
      <span>{message}</span>
      {action && (
        <button
          type="button"
          className="notice-action"
          onClick={() => {
            dismissNotice();
            action.run();
          }}
        >
          {action.label}
        </button>
      )}
      <button type="button" className="icon-btn" aria-label="Dismiss" onClick={dismissNotice}>
        <Icon name="close" size={18} />
      </button>
    </div>
  );
}
