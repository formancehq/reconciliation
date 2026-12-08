/**
 * Lightweight data hooks for the recon API (no React Query dependency).
 *
 * `useReconResource` is a minimal fetch-on-mount resource with manual refetch.
 * A write needs no retry before the refresh: the control ledger's reads are
 * linearizable, so a read after a write returned sees it
 * (internal/controlstate/ledgerstate, List).
 */
import { useCallback, useEffect, useRef, useState } from 'react';

export interface ReconResource<T> {
  data: T | undefined;
  error: unknown;
  /** True during the very first load (no data yet). */
  loading: boolean;
  /** True while a refetch is in flight (data may already be shown). */
  refreshing: boolean;
  refetch: () => Promise<void>;
  /** Optimistic/local override of the current data. */
  setData: (updater: T | ((prev: T | undefined) => T)) => void;
}

/**
 * Fetch `fetcher(signal)` on mount and whenever `deps` change. Returns the current
 * value plus a `refetch`. Stale responses (a newer request started meanwhile)
 * are aborted and discarded so out-of-order resolutions can't clobber fresh data.
 */
export function useReconResource<T>(
  fetcher: (signal: AbortSignal) => Promise<T>,
  deps: unknown[]
): ReconResource<T> {
  const [data, setDataState] = useState<T | undefined>(undefined);
  const [error, setError] = useState<unknown>(undefined);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const reqId = useRef(0);
  const hasData = useRef(false);
  const activeRequest = useRef<AbortController | undefined>(undefined);

  // Keep the latest fetcher without making it a dependency (callers commonly
  // pass an inline closure that changes identity every render). Updated in an
  // effect (not during render) so it's fresh before the deps-effect fires
  // `run` — effects run top-to-bottom, and this is declared first.
  const fetcherRef = useRef(fetcher);
  useEffect(() => { fetcherRef.current = fetcher; });

  const run = useCallback(async () => {
    activeRequest.current?.abort(
      new DOMException("Reconciliation request superseded", "AbortError")
    );
    const controller = new AbortController();
    activeRequest.current = controller;
    const id = ++reqId.current;
    if (hasData.current) setRefreshing(true);
    else setLoading(true);
    try {
      const result = await fetcherRef.current(controller.signal);
      if (id !== reqId.current) return; // superseded
      setDataState(result);
      hasData.current = true;
      setError(undefined);
    } catch (err) {
      if (id !== reqId.current) return;
      if (controller.signal.aborted) return;
      setError(err);
    } finally {
      if (id === reqId.current) {
        activeRequest.current = undefined;
        setLoading(false);
        setRefreshing(false);
      }
    }
  }, []);

  useEffect(() => {
    void run();
    return () => {
      const controller = activeRequest.current;
      if (!controller) return;
      ++reqId.current;
      activeRequest.current = undefined;
      controller.abort(
        new DOMException("Reconciliation request disposed", "AbortError")
      );
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);

  const setData = useCallback((updater: T | ((prev: T | undefined) => T)) => {
    setDataState((prev) => (typeof updater === 'function' ? (updater as (p: T | undefined) => T)(prev) : updater));
    hasData.current = true;
  }, []);

  return { data, error, loading, refreshing, refetch: run, setData };
}
