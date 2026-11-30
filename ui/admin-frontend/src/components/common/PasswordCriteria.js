import React from "react";
import { Box, FormHelperText } from "@mui/material";
import CheckCircleOutlineIcon from "@mui/icons-material/CheckCircleOutline";
import CancelOutlinedIcon from "@mui/icons-material/CancelOutlined";
import { checkPassword, getPasswordPolicy, passwordCriteria } from "../../common/passwordPolicy";

// PasswordCriteria is the hint list shown under every password field that
// sets a password: one line per rule of the server's policy, green when met.
const PasswordCriteria = ({ password = "", policy = getPasswordPolicy(), sx }) => {
  const met = checkPassword(password, policy);
  return (
    <Box sx={{ mt: 1, ...sx }} data-testid="password-criteria">
      {passwordCriteria(policy).map(({ key, label }) => (
        <FormHelperText
          key={key}
          error={!met[key]}
          data-testid={`password-criterion-${key}`}
          data-met={met[key] ? "true" : "false"}
          sx={{
            display: "flex",
            alignItems: "center",
            color: met[key] ? "success.main" : "error.main",
            ml: 0,
          }}
        >
          {met[key] ? (
            <CheckCircleOutlineIcon color="success" fontSize="small" sx={{ mr: 1 }} />
          ) : (
            <CancelOutlinedIcon color="error" fontSize="small" sx={{ mr: 1 }} />
          )}
          {label}
        </FormHelperText>
      ))}
    </Box>
  );
};

export default PasswordCriteria;
