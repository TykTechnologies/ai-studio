import React, { useCallback, useEffect, useState } from "react";
import { Stack, Typography } from "@mui/material";
import apiClient from "../../../utils/apiClient";
import Section from "../../common/Section";
import { P } from "../../../rbac/permissions";
import { usePermissions } from "../../../context/PermissionsContext";
import { SecondaryOutlineButton } from "../../../styles/sharedStyles";
import RateLimitsDrawer from "./RateLimitsDrawer";

/**
 * The "Rate limits" section of an existing LLM (LLM Editor and detail
 * page): how many rules it has, and a button opening the drawer. With no
 * rules, writers also get "Add rate limit", which opens the drawer
 * straight into the add-rule form. Users without LLM write in the LLM's
 * Workspace get the drawer read-only.
 */
const RateLimitsSection = ({ llmId, llmName, workspaceId, modelOptions = [], hasAllowedModels }) => {
  const { can, canIn } = usePermissions();
  const canWrite = canIn && workspaceId !== undefined && workspaceId !== null ? canIn(workspaceId, P.LLMS_WRITE) : can(P.LLMS_WRITE);
  const [open, setOpen] = useState(false);
  const [adding, setAdding] = useState(false);
  const [count, setCount] = useState(null);

  const loadCount = useCallback(async () => {
    try {
      const res = await apiClient.get(`/llms/${llmId}/rate-limit-rules`);
      setCount((res.data?.data?.rules || []).length);
    } catch (err) {
      setCount(null);
    }
  }, [llmId]);

  useEffect(() => {
    if (llmId) loadCount();
  }, [llmId, loadCount]);

  const openDrawer = (add) => {
    setAdding(add);
    setOpen(true);
  };

  const summary =
    count === null ? "" : count === 0 ? "No rate limits." : count === 1 ? "1 rate limit." : `${count} rate limits.`;

  return (
    <Section
      title="Rate limits"
      description="Per-LLM limits on requests, tokens and concurrent requests, enforced by Microgateways."
      actions={
        <Stack direction="row" spacing={1}>
          {canWrite && count === 0 && (
            <SecondaryOutlineButton onClick={() => openDrawer(true)}>Add rate limit</SecondaryOutlineButton>
          )}
          <SecondaryOutlineButton onClick={() => openDrawer(false)}>
            {canWrite ? "Manage rate limits" : "View rate limits"}
          </SecondaryOutlineButton>
        </Stack>
      }
    >
      <Typography variant="body2" color="text.secondary">
        {summary}
      </Typography>
      <RateLimitsDrawer
        open={open}
        onClose={() => setOpen(false)}
        onRules={(rules) => setCount(rules.length)}
        llmId={llmId}
        llmName={llmName}
        modelOptions={modelOptions}
        hasAllowedModels={hasAllowedModels}
        readOnly={!canWrite}
        startAdding={adding}
      />
    </Section>
  );
};

export default RateLimitsSection;
