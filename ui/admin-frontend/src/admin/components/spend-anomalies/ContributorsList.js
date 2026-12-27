import React from "react";
import { Box, List, ListItem, ListItemText, Typography } from "@mui/material";
import Unverified from "../common/Unverified";
import { DRIVER_LABELS, formatAmount, label } from "./format";

// What a contributor's dimension is, as the detector names it.
export const DIMENSION_LABELS = {
  model: "Model",
  app: "App",
  llm: "LLM",
  token_type: "Token type",
  user: "User",
  on_behalf_of: "On behalf of",
  acting_agent: "Acting agent",
  interaction_type: "Interaction",
  service_tier: "Service tier",
  project: "Project",
  agent_type: "Agent type",
};

/**
 * ContributorsList shows an anomaly's top contributors (at most 3, then the
 * largest project and agent type; each the actual against the expected
 * amount) and, when given, its driver. An empty
 * list means the contributors were not computed: the anomaly was raised in a
 * mass event, past the per-run cap. Shared by the admin drawer and the portal.
 */
const ContributorsList = ({ contributors, metric, currency, driver }) => {
  const items = contributors || [];
  return (
    <Box>
      {driver && (
        <Typography variant="body2" sx={{ mb: 1 }}>
          <strong>Driver:</strong> {label(DRIVER_LABELS, driver)}
        </Typography>
      )}
      {items.length === 0 ? (
        <Typography variant="body2" color="text.secondary">
          Contributors not computed (mass event). Many scopes broke out at once, so only the largest were broken down.
        </Typography>
      ) : (
        <List dense disablePadding aria-label="Top contributors">
          {items.map((c) => (
            <ListItem key={`${c.dimension}:${c.value}`} disableGutters>
              <ListItemText
                primary={
                  <>
                    {`${label(DIMENSION_LABELS, c.dimension)}: ${c.value || "—"}`}{" "}
                    {c.dimension === "on_behalf_of" && <Unverified verification={c.verification} sayMissing />}
                  </>
                }
                secondary={`${formatAmount(metric, currency, c.actual)} (expected ${formatAmount(metric, currency, c.expected)})`}
              />
            </ListItem>
          ))}
        </List>
      )}
    </Box>
  );
};

export default ContributorsList;
