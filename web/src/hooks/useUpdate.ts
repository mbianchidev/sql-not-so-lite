import { useCallback, useEffect, useState } from 'react';
import { api, type UpdateAction, type UpdateStatus } from '../api/client';

export const BUSY_STATES: UpdateStatus['state'][] = ['checking', 'downloading', 'installing', 'waiting', 'restarting'];

export function useUpdate() {
  const [status, setStatus] = useState<UpdateStatus | null>(null);
  const [initialVersion, setInitialVersion] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const accept = useCallback((next: UpdateStatus) => {
    setStatus(next);
    setInitialVersion((current) => current ?? next.current_version);
  }, []);

  const busy = status !== null && BUSY_STATES.includes(status.state);
  useEffect(() => {
    let active = true;
    const load = async () => {
      try {
        const next = await api.getUpdate();
        if (active) accept(next);
      } catch {
        // The footer already reports an unreachable daemon, which is expected during a restart.
      }
    };
    void load();
    const interval = setInterval(load, busy ? 1000 : 10_000);
    return () => { active = false; clearInterval(interval); };
  }, [accept, busy]);

  const act = async (action: UpdateAction) => {
    setError(null);
    try {
      accept(await api.sendUpdateAction(action));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'The daemon did not accept the change.');
    }
  };

  // The open page still runs the old version's scripts after the daemon switched.
  const outdatedPage = status !== null && initialVersion !== null && status.current_version !== initialVersion;
  return { status, error, act, outdatedPage };
}
