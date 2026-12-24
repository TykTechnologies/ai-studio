import React, { useState, useEffect } from "react";
import { Box, Alert, Typography, useTheme } from "@mui/material";
import { Link as RouterLink } from "react-router-dom";
import pubClient from "../../admin/utils/pubClient";
import AuthLayout from "./AuthLayout";
import { hostLoginURL, isHostAuth, withBase } from "../../runtimeConfig";
import { hostSignInURL, requestedReturnPath, ssoLoginURL } from "../../admin/utils/authRedirect";
import { PrimaryButton } from "../../admin/styles/sharedStyles";
import {
  StyledTextField,
  FormLabel,
  FormLink,
  FormText
} from "../styles/authStyles";
import { buildIdentity } from "../../admin/utils/identityStore";

const Login = () => {
  const theme = useTheme();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState(null);
  const [ssoEnabled, setSSOEnabled] = useState(false);
  const [ssoProfile, setSSOProfile] = useState(null);

  useEffect(() => {
    const fetchSSOConfig = async () => {
      try {
        const configResponse = await pubClient.get("/auth/config");
        const tibEnabled = configResponse.data.tibEnabled;
        setSSOEnabled(tibEnabled);
        
        if (tibEnabled) {
          const profileResponse = await pubClient.get("/login-sso-profile");
          if (profileResponse.data?.data) {
            setSSOProfile(profileResponse.data.data);
          }
        }
      } catch (err) {
        console.error("Error fetching SSO config:", err);
      }
    };
    
    fetchSSOConfig();
  }, []);

  const handleSubmit = async (e) => {
    e.preventDefault();
    setError(null);
    try {
      const loginResponse = await pubClient.post("/auth/login", {
        data: {
          type: "login",
          attributes: { email, password },
        },
      });

      if (loginResponse.data.message === "Login successful") {
        // Get user entitlements to determine where to redirect
        const userResponse = await pubClient.get("/common/me");
        const { ui_options } = userResponse.data.attributes || {};
        // The identity store decides who has an admin surface (the same rule
        // as the /admin route gate): anyone holding an administrative role,
        // including one whose only roles are scoped to a Workspace (.57).
        const identity = buildIdentity(userResponse.data);

        let home = null;
        if (identity?.isFullAdmin || identity?.hasAdminAccess) {
          home = "/admin";
        } else if (ui_options?.show_portal) {
          home = "/portal/dashboard";
        } else if (ui_options?.show_chat) {
          home = "/chat/dashboard";
        }
        if (!home) {
          setError("Your account doesn't have access to any features.");
          return;
        }
        // A deep link that sent the visitor here (/login?next=...) wins over
        // the home surface; the route guards still apply once it loads.
        window.location.href = withBase(requestedReturnPath() || home);
      }
    } catch (err) {
      console.error("Login error:", err);
      if (err.response) {
        if (err.response.data && err.response.data.error) {
          setError(err.response.data.error);
        } else if (
          err.response.data.errors &&
          err.response.data.errors.length > 0
        ) {
          setError(err.response.data.errors[0].detail);
        } else {
          setError("An unexpected error occurred. Please try again.");
        }
      } else {
        setError("An unexpected error occurred. Please try again.");
      }
    }
  };

  return (
    <AuthLayout>
      <Typography variant="headingXLarge" component="h1" gutterBottom align="center" color="text.primary">
        Log in to your account
      </Typography>
      
      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      
      <form onSubmit={handleSubmit}>
        <Box mb={2} mt={2}>
          <FormLabel component="label" htmlFor="email">
            Email address
          </FormLabel>
          <StyledTextField
            id="email"
            fullWidth
            type="email"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            required
            autoComplete="username"
            autoFocus
            variant="outlined"
          />
        </Box>
        
        <Box mb={3}>
          <FormLabel component="label" htmlFor="password">
            Password
          </FormLabel>
          <StyledTextField
            id="password"
            fullWidth
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            required
            autoComplete="current-password"
            variant="outlined"
          />
        </Box>
        
        <Box sx={{ display: 'flex', justifyContent: 'center', width: '100%', mb: 3 }}>
          <PrimaryButton
            type="submit"
            variant="contained"
          >
            Log in
          </PrimaryButton>
        </Box>
      </form>
      
      <Box sx={{ textAlign: "center" }}>
        <FormText sx={{ mb: 1 }}>
          Don't have an account?
          <FormLink component={RouterLink} to="/register" ml={1}>
            Sign up
          </FormLink>
        </FormText>
        
        <FormLink component={RouterLink} to="/forgot-password">
          Forgot password?
        </FormLink>
      </Box>
      
      {ssoEnabled && ssoProfile && (
        <>
          <Box
            sx={{
              display: 'flex',
              alignItems: 'center',
              mt: 5,
              mb: 3,
              "&::before, &::after": {
                content: '""',
                flex: 1,
                borderBottom: `1px solid ${theme.palette.background.buttonPrimaryOutlineHover}`
              }
            }}
          >
            <Typography
              variant="headingSmall"
              color={theme.palette.custom.white}
              sx={{ mx: 2 }}
            >
              OR
            </Typography>
          </Box>
          
          <Box sx={{ display: 'flex', justifyContent: 'center', width: '100%' }}>
            <PrimaryButton
              component="a"
              href={ssoLoginURL(ssoProfile.attributes.login_url)}
              variant="contained"
            >
              Log in with SSO
            </PrimaryButton>
          </Box>
        </>
      )}
    </AuthLayout>
  );
};

// HostSignIn stands in for the login form when the application Studio is
// embedded in signs users in: it sends the visitor to the host's sign-in.
const HostSignIn = () => {
  const loginURL = hostLoginURL();
  useEffect(() => {
    if (loginURL) {
      window.location.assign(hostSignInURL());
    }
  }, [loginURL]);
  return (
    <AuthLayout>
      <Typography variant="bodyLargeDefault">
        Sign in through the application AI Studio is part of.
      </Typography>
    </AuthLayout>
  );
};

const LoginPage = () => (isHostAuth() ? <HostSignIn /> : <Login />);

export default LoginPage;
