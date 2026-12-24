import React from "react";
import { Box, CircularProgress, Typography, TextField } from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";

const DateRangePicker = ({
  startDate,
  endDate,
  onStartDateChange,
  onEndDateChange,
  onUpdate,
  updateMode = "immediate",
  label = "Date range:",
  // minDate and maxDate (YYYY-MM-DD) bound both inputs; optional.
  minDate,
  maxDate,
  // updating disables Update and labels it "Loading…" while the last
  // update's data is still loading; optional.
  updating = false,
}) => {
  const bounds = { min: minDate, max: maxDate };
  return (
    <Box display="flex" justifyContent="flex-end" alignItems="center" gap={2}>
      <Typography
        variant="body2"
        sx={{
          mr: 2,
          fontWeight: "medium",
          fontSize: "0.875rem",
          color: "text.secondary",
        }}
      >
        {label}
      </Typography>
      <TextField
        label="Start Date"
        type="date"
        value={startDate}
        onChange={(e) => {
          onStartDateChange(e.target.value);
          if (updateMode === "immediate") {
            onUpdate?.();
          }
        }}
        InputLabelProps={{ shrink: true }}
        inputProps={bounds}
        size="small"
        sx={{ mr: 2, width: "140px" }}
      />
      <TextField
        label="End Date"
        type="date"
        value={endDate}
        onChange={(e) => {
          onEndDateChange(e.target.value);
          if (updateMode === "immediate") {
            onUpdate?.();
          }
        }}
        InputLabelProps={{ shrink: true }}
        inputProps={bounds}
        size="small"
        sx={{ width: "140px" }}
      />
      {updateMode === "manual" && (
        <PrimaryButton
          variant="contained"
          onClick={onUpdate}
          size="small"
          disabled={updating}
          startIcon={updating ? <CircularProgress size={14} color="inherit" /> : undefined}
        >
          {updating ? "Loading…" : "Update"}
        </PrimaryButton>
      )}
    </Box>
  );
};

export default DateRangePicker;
