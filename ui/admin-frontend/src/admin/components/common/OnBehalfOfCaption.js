import React from "react";
import { Box } from "@mui/material";
import CaptionLine from "./CaptionLine";
import Unverified from "./Unverified";

/**
 * Who a proxied call was for and the agent that made it, when an edge auth
 * plugin said (a delegated token's subject and its act/azp). Rendered under a
 * proxy log row's timestamp; nothing when neither is set. A subject that was
 * not verified is marked as such. The OAuth client and the assurance say why
 * the call counted as delegated. Audit information:
 * the App and its owner are still who the call is billed and authorised as.
 */
const OnBehalfOfCaption = ({ attributes }) => {
  const onBehalfOf = attributes?.on_behalf_of;
  const actingAgent = attributes?.acting_agent;
  const { client_id: client, assurance, subject_verification: verification } = attributes?.identity || {};
  if (!onBehalfOf && !actingAgent && !client && !assurance) return null;
  return (
    <Box sx={{ mt: 0.5 }} data-testid="on-behalf-of">
      {onBehalfOf && (
        <CaptionLine label="For" value={onBehalfOf}>
          <Unverified verification={verification} />
        </CaptionLine>
      )}
      {actingAgent && <CaptionLine label="Acting agent" value={actingAgent} />}
      {client && <CaptionLine label="OAuth client" value={client} />}
      {assurance && <CaptionLine label="Assurance" value={assurance} />}
    </Box>
  );
};

export default OnBehalfOfCaption;
