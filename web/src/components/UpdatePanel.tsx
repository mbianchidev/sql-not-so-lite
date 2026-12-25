import { useRef } from 'react';
import { createPortal } from 'react-dom';
import type { UpdateStatus } from '../api/client';
import { BUSY_STATES, useUpdate } from '../hooks/useUpdate';
import { formatBytes } from '../utils/format';
import { Icon } from './Icon';

function describe(status: UpdateStatus): string {
  const latest = status.latest_version;
  switch (status.state) {
    case 'checking': return 'Checking for a new release...';
    case 'downloading': return `Downloading version ${latest}...`;
    case 'installing': return `Installing version ${latest}...`;
    case 'waiting': return `Version ${latest} is ready. Waiting for running queries to finish...`;
    case 'restarting': return `Restarting into version ${latest}...`;
    case 'available':
    case 'manual': return `Version ${latest} is available.`;
    case 'failed': return latest && latest !== status.current_version
      ? `Version ${latest} could not be installed. Version ${status.current_version} keeps running.`
      : 'Could not check for a new release.';
    case 'disabled': return 'Development builds do not update themselves.';
    default: return status.checked_at ? 'You have the latest version.' : 'No check has run yet.';
  }
}

function formatTime(value: string): string {
  return new Date(value).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
}

export function UpdatePanel() {
  const { status, error, act, outdatedPage } = useUpdate();
  const dialog = useRef<HTMLDialogElement>(null);
  if (!status) return null;

  const busy = BUSY_STATES.includes(status.state);
  const attention = outdatedPage || ['available', 'manual', 'failed'].includes(status.state);
  const pending = !busy && status.latest_version !== undefined && status.latest_version !== status.current_version;
  const label = attention ? 'Updates, needs attention' : 'Updates';

  return (
    <>
      <button className="btn-icon update-button" onClick={() => dialog.current?.showModal()} aria-label={label} title={label} aria-haspopup="dialog">
        <Icon name="download" />
        {attention && <span className="update-dot" aria-hidden="true" />}
      </button>
      {createPortal(<dialog ref={dialog} className="update-dialog" aria-labelledby="update-title" onClick={(event) => { if (event.target === event.currentTarget) dialog.current?.close(); }}>
        <div className="update-content">
          <header>
            <h2 id="update-title">Updates</h2>
            <button className="btn-icon" onClick={() => dialog.current?.close()} aria-label="Close updates"><Icon name="close" /></button>
          </header>
          <p className="update-version">Installed version <strong>{status.current_version}</strong></p>
          {outdatedPage ? (
            <div className="update-reload">
              <p role="status">The daemon was updated. Reload this page to use the new version. Unsaved SQL is lost.</p>
              <button className="btn-primary" onClick={() => window.location.reload()}><Icon name="refresh" /> Reload page</button>
            </div>
          ) : <p role="status">{describe(status)}</p>}
          {status.state === 'downloading' && status.total_bytes && (
            <div className="update-progress">
              <progress aria-label="Download progress" value={status.downloaded_bytes ?? 0} max={status.total_bytes} />
              <span>{formatBytes(status.downloaded_bytes ?? 0)} of {formatBytes(status.total_bytes)}</span>
            </div>
          )}
          {status.message && <p className="update-message">{status.message}</p>}
          {status.error && <div className="error-msg" role="alert">{status.error}</div>}
          {error && <div className="error-msg" role="alert">{error}</div>}
          {status.deferred_until && <p>Automatic installation is postponed until {formatTime(status.deferred_until)}.</p>}
          {status.state !== 'disabled' && (
            <>
              <div className="update-actions">
                {pending && status.can_install && <button className="btn-primary" onClick={() => void act('install')}>Install now</button>}
                {status.automatic && status.can_install && !status.deferred_until && (pending || (busy && status.state !== 'restarting')) && (
                  <button className="btn-sm" onClick={() => void act('defer')}>Postpone 24 hours</button>
                )}
                <button className="btn-sm" onClick={() => void act('check')} disabled={busy}><Icon name="refresh" /> Check now</button>
              </div>
              <label className="update-toggle">
                <input type="checkbox" checked={status.automatic} disabled={!status.configurable} onChange={(event) => void act(event.target.checked ? 'resume' : 'pause')} />
                {status.can_install ? 'Install new releases automatically' : 'Check for new releases automatically'}
              </label>
              {!status.configurable && <p className="update-note">Turned off by the daemon configuration.</p>}
            </>
          )}
          {status.last_update && <p className="update-note">Last updated from {status.last_update.from} to {status.last_update.to} on {formatTime(status.last_update.at)}.</p>}
          {status.checked_at && <p className="update-note">Last checked {formatTime(status.checked_at)}.</p>}
        </div>
      </dialog>, document.body)}
    </>
  );
}
