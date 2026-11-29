import { useEffect, useRef } from 'preact/hooks';
import { onWSFrame, wsStatus, watchMonitor } from '../api/ws';

export function useLiveFrames(onFrame) {
  const onFrameRef = useRef(onFrame);
  onFrameRef.current = onFrame;
  useEffect(() => onWSFrame((frame) => onFrameRef.current(frame)), []);
}

export function useMonitorWatch(monitorId) {
  useEffect(() => watchMonitor(monitorId), [monitorId]);
}

export function useLiveRefresh(refresh, { delay = 1000, match } = {}) {
  const refreshRef = useRef(refresh);
  refreshRef.current = refresh;
  const matchRef = useRef(match);
  matchRef.current = match;

  useEffect(() => {
    let timer = null;
    let disposed = false;
    let running = false;
    let again = false;
    let missedWhileHidden = false;
    let prevStatus = wsStatus.peek();

    const hidden = () => typeof document !== 'undefined' && document.visibilityState === 'hidden';

    async function run() {
      timer = null;
      if (disposed) return;
      if (running) {
        again = true;
        return;
      }
      running = true;
      try {
        await refreshRef.current();
      } catch (_) {
      } finally {
        running = false;
        if (again) {
          again = false;
          schedule();
        }
      }
    }

    function schedule() {
      if (disposed) return;
      if (hidden()) {
        missedWhileHidden = true;
        return;
      }
      if (timer) return;
      timer = setTimeout(run, delay);
    }

    function frameMatches(frame) {
      const fn = matchRef.current;
      if (!fn) return false;
      try { return !!fn(frame); } catch (_) { return false; }
    }

    const unsubFrames = onWSFrame((frame) => {
      if (frameMatches(frame)) schedule();
    });

    const unsubStatus = wsStatus.subscribe((s) => {
      if (s === 'live' && (prevStatus === 'reconnecting' || prevStatus === 'stopped')) schedule();
      prevStatus = s;
    });

    function onVisibility() {
      if (!hidden() && missedWhileHidden) {
        missedWhileHidden = false;
        schedule();
      }
    }
    document.addEventListener('visibilitychange', onVisibility);

    return () => {
      disposed = true;
      unsubFrames();
      unsubStatus();
      document.removeEventListener('visibilitychange', onVisibility);
      if (timer) clearTimeout(timer);
      timer = null;
    };
  }, [delay]);
}
