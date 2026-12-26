import React from "react";
import { Box, Tooltip, Typography } from "@mui/material";

/**
 * One value under a proxy log row's timestamp, such as an id: cut off at the
 * column's width instead of wrapped, whole on hover or focus. Children, such as
 * the mark of a name that was not verified, are never cut off.
 */
const CaptionLine = ({ label, value, mono = false, children }) => (
  <Box sx={{ display: "flex", flexWrap: "wrap", columnGap: 0.5 }}>
    <Tooltip title={value} describeChild>
      <Typography
        variant="caption"
        color="text.secondary"
        component="div"
        noWrap
        tabIndex={0}
        sx={{ maxWidth: "100%", fontFamily: mono ? "monospace" : undefined }}
      >
        {label && `${label}: `}
        {value}
      </Typography>
    </Tooltip>
    {children && " "}
    {children}
  </Box>
);

export default CaptionLine;
