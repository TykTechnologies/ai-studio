import { useCallback, useState } from "react";
import { DEFAULT_PERCENTILE, PERCENTILES } from "./performanceFormat";
import { getIdentity } from "../../utils/identityStore";

// PERCENTILE_KEY is where the selected percentile is remembered, so it
// survives reloads and applies on every performance view; per signed-in
// user (performance.percentile.<user id>).
export const PERCENTILE_KEY = "performance.percentile";

export const percentileKey = () => {
  const id = getIdentity()?.id;
  return id ? `${PERCENTILE_KEY}.${id}` : PERCENTILE_KEY;
};

export const readPercentile = () => {
  try {
    const v = parseInt(window.localStorage.getItem(percentileKey()), 10);
    return PERCENTILES.includes(v) ? v : DEFAULT_PERCENTILE;
  } catch (e) {
    return DEFAULT_PERCENTILE;
  }
};

// usePercentile is the remembered percentile (p95 by default) and its
// setter.
const usePercentile = () => {
  const [percentile, setState] = useState(readPercentile);
  const setPercentile = useCallback((p) => {
    if (!PERCENTILES.includes(p)) return;
    setState(p);
    try {
      window.localStorage.setItem(percentileKey(), String(p));
    } catch (e) {
      // private mode: the choice just is not remembered
    }
  }, []);
  return [percentile, setPercentile];
};

export default usePercentile;
