import type { StatsInfo } from '../api/client';
import { formatBytes, formatUptime } from '../utils/format';

interface Props {
  stats: StatsInfo | null;
  error: string | null;
}

export function StatsPanel({ stats, error }: Props) {
  return (
    <div className="stats-panel">
      <span className={`connection-status ${error ? 'offline' : stats ? 'online' : ''}`} role="status" title={error ?? 'Local SQLite daemon'}>
        <span className="status-dot" />
        {error ? 'Daemon unavailable' : stats ? 'Daemon connected' : 'Connecting...'}
      </span>
      {stats && !error && (
        <dl>
          <div><dt>Version</dt><dd>{stats.version}</dd></div>
          <div><dt>Uptime</dt><dd>{formatUptime(stats.uptime_seconds)}</dd></div>
          <div><dt>Open databases</dt><dd>{stats.active_databases}</dd></div>
          <div><dt>Memory</dt><dd>{formatBytes(stats.memory_alloc)}</dd></div>
          <div><dt>Goroutines</dt><dd>{stats.goroutines}</dd></div>
        </dl>
      )}
    </div>
  );
}
