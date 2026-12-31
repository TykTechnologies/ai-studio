import { useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import agentTracingService from "../../services/agentTracingService";
import { useSessionDetail } from "./SessionDetailContext";
import { ms } from "./spanModel";

// ?span=<span id> on the session detail page opens the session at that step.

export const SPAN_PARAM = "span";
const SPAN_ID = /^[0-9a-f]{16}$/;

const messages = {
  malformed: "The link to a step in this session is not valid.",
  notFound: "The linked step is not in this session, or it has expired.",
  failed: "Could not look up the linked step. Reload the page to try again.",
};

/**
 * Looks up the step the page was opened at, once the session's detail is
 * known (span ids are unique only within an App). Answers { pending, span,
 * message }: the span, or why it cannot be shown.
 */
export const useLinkedSpan = (detail) => {
  const [searchParams] = useSearchParams();
  // Only the link the page was opened with: later changes are the page's own.
  const [spanId] = useState(() => searchParams.get(SPAN_PARAM));
  const [state, setState] = useState(() => {
    if (!spanId) return { pending: false };
    return SPAN_ID.test(spanId) ? { pending: true } : { pending: false, message: messages.malformed };
  });
  const { pending } = state;
  const sessionId = detail?.session?.id;
  const appId = detail?.session?.app_id;

  useEffect(() => {
    if (!pending || !sessionId) return undefined;
    let cancelled = false;
    agentTracingService.getSpan(spanId, appId).then(
      (d) => {
        if (cancelled) return;
        if (!d?.span || d.session_id !== sessionId) setState({ pending: false, message: messages.notFound });
        // Without its time, the part of a large session that holds it is unknown.
        else if (!Number.isFinite(ms(d.span.start_time))) setState({ pending: false, message: messages.failed });
        else setState({ pending: false, span: d.span });
      },
      (error) => !cancelled && setState({ pending: false, message: error?.response?.status === 404 ? messages.notFound : messages.failed }),
    );
    return () => {
      cancelled = true;
    };
  }, [pending, spanId, sessionId, appId]);

  return state;
};

/** Keeps ?span= on the step open in the drawer, without adding to the browser history. */
export const useSpanParam = () => {
  const { drawerSpanId } = useSessionDetail();
  const [, setSearchParams] = useSearchParams();
  const shown = useRef(drawerSpanId);
  useEffect(() => {
    if (shown.current === drawerSpanId) return;
    shown.current = drawerSpanId;
    setSearchParams(
      (current) => {
        const params = new URLSearchParams(current);
        if (drawerSpanId) params.set(SPAN_PARAM, drawerSpanId);
        else params.delete(SPAN_PARAM);
        return params;
      },
      { replace: true },
    );
  }, [drawerSpanId, setSearchParams]);
};
