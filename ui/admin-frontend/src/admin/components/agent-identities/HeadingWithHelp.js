import React from "react";
import { Box, Tooltip } from "@mui/material";
import InfoOutlinedIcon from "@mui/icons-material/InfoOutlined";

/** A column heading or field label with an info icon that shows help; iconLabel names the icon for screen readers. */
const HeadingWithHelp = ({ label, help, iconLabel }) => (
  <Box component="span" sx={{ display: "inline-flex", alignItems: "center", gap: 0.5 }}>
    {label}
    <Tooltip title={help}>
      <InfoOutlinedIcon fontSize="inherit" tabIndex={0} role="img" aria-label={iconLabel} aria-hidden={false} />
    </Tooltip>
  </Box>
);

export default HeadingWithHelp;
