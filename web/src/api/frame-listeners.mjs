export function createFrameListeners(reportError = (err) => console.error('live frame listener failed', err)) {
  const listeners = new Set();
  return {
    add(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    emit(frame) {
      for (const listener of [...listeners]) {
        try { listener(frame); } catch (err) { reportError(err); }
      }
    },
  };
}
