export const DEFAULT_WATCH_RETRY_MS = 6000;

export function rateLimitedWatch(frame) {
  if (!frame || frame.type !== 'error' || frame.code !== 'rate_limited' || !frame.id) return null;
  const seconds = Number(frame.retry_after);
  const delayMs = Number.isFinite(seconds) && seconds > 0 ? seconds * 1000 : DEFAULT_WATCH_RETRY_MS;
  return { id: frame.id, delayMs };
}
