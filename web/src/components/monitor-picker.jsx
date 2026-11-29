import { useState, useRef, useEffect } from 'preact/hooks';
import { getWithHeaders } from '../api/client';
import { fetchMonitorPage, fetchMonitorNames } from '../api/monitors.mjs';
import { ChannelCombobox } from './combobox.jsx';
import './monitor-picker.css';
import {
  MONITOR_SUGGESTIONS,
  MONITOR_SEARCH_DELAY_MS,
  pickerOptions,
  namesFromLookup,
  mergeNames,
  unnamedIds,
} from './monitor-picker-state.mjs';

export function useMonitorSearch() {
  const [results, setResults] = useState([]);
  const [names, setNames] = useState({});
  const [failed, setFailed] = useState(false);
  const namesRef = useRef(names);
  namesRef.current = names;
  const searchRef = useRef({ seq: 0, timer: null });

  useEffect(() => () => clearTimeout(searchRef.current.timer), []);

  function searchNow(q) {
    const search = searchRef.current;
    const seq = ++search.seq;
    setFailed(false);
    return fetchMonitorPage({ limit: MONITOR_SUGGESTIONS, q }, getWithHeaders)
      .then(page => {
        if (seq !== search.seq) return;
        setResults(page.monitors);
        setNames(prev => mergeNames(prev, page.monitors));
      })
      .catch(() => { if (seq === search.seq) setFailed(true); });
  }

  function search(q) {
    const s = searchRef.current;
    clearTimeout(s.timer);
    s.timer = setTimeout(() => searchNow(q), MONITOR_SEARCH_DELAY_MS);
  }

  async function resolve(ids) {
    const wanted = unnamedIds(ids, namesRef.current);
    if (wanted.length === 0) return;
    try {
      const found = await fetchMonitorNames(wanted, getWithHeaders);
      setNames(prev => ({ ...prev, ...namesFromLookup(wanted, found) }));
    } catch (_) {
      setFailed(true);
    }
  }

  function retry(ids = []) {
    searchNow('');
    resolve(ids);
  }

  return { results, names, failed, search, searchNow, resolve, retry };
}

export function MonitorPicker({ id, labelId, monitors, value, onSelect, emptyLabel, exclude, placeholder, describedBy, invalid }) {
  return (
    <ChannelCombobox id={id} labelId={labelId}
      options={pickerOptions({ results: monitors.results, value, names: monitors.names, emptyLabel, exclude })}
      value={value}
      onSelect={onSelect}
      onQuery={monitors.search}
      placeholder={placeholder || 'Search monitors'}
      noun="monitor"
      invalid={invalid}
      describedBy={describedBy} />
  );
}
