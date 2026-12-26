import React from "react";
import { Box } from "@mui/material";
import CaptionLine from "./CaptionLine";

/**
 * A proxy log row's request ids, under its timestamp: the gateway's own (the
 * X-Tyk-AI-Request-ID it answered with, also on the request's compliance
 * events) and the caller's X-Request-ID when it sent one. Nothing for rows
 * from before request ids were recorded.
 */
const RequestIdCaption = ({ attributes }) => {
  const requestId = attributes?.request_id;
  const clientId = attributes?.client_request_id;
  if (!requestId && !clientId) return null;
  return (
    <Box sx={{ mt: 0.5 }} data-testid="request-id">
      {requestId && <CaptionLine value={requestId} mono />}
      {clientId && <CaptionLine label="Client" value={clientId} mono />}
    </Box>
  );
};

export default RequestIdCaption;
