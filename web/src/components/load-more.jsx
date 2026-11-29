import { useEffect, useRef } from 'preact/hooks';
import './load-more.css';

const SENTINEL_MARGIN = '600px';

export function LoadMoreSentinel({ active, loading, onMore, noun }) {
  const ref = useRef(null);
  const onMoreRef = useRef(onMore);
  onMoreRef.current = onMore;

  useEffect(() => {
    const el = ref.current;
    if (!el || !active || loading || typeof IntersectionObserver === 'undefined') return undefined;
    const observer = new IntersectionObserver((entries) => {
      if (entries.some(e => e.isIntersecting)) onMoreRef.current();
    }, { rootMargin: SENTINEL_MARGIN });
    observer.observe(el);
    return () => observer.disconnect();
  }, [active, loading]);

  if (!active) return null;
  return (
    <div ref={ref} class="list-load-more" aria-live="polite">
      {loading ? `Loading more ${noun}...` : (
        <button type="button" class="btn btn-sm" onClick={() => onMore()}>Load more {noun}</button>
      )}
    </div>
  );
}
