import React, { useCallback, useEffect, useState } from "react";
import {
  Alert,
  Box,
  Button,
  IconButton,
  MenuItem,
  Stack,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import DeleteOutlineIcon from "@mui/icons-material/DeleteOutline";
import apiClient from "../../utils/apiClient";
import { isEnterpriseFeature, isPermissionDenied } from "../../utils/apiErrors";

const apiError = (err, fallback) => err?.response?.data?.errors?.[0]?.detail || fallback;

const SOURCE_LABELS = { admin: "Linked by an administrator", jit: "Created on first request" };

/**
 * The token subjects linked to a user (identity contract R12): a verified
 * token of a linked subject acts as this user. Full administrators;
 * hidden in Community Edition and from anyone else.
 */
const UserExternalIdentitiesSection = ({ userId }) => {
  const [links, setLinks] = useState(null);
  const [issuers, setIssuers] = useState([]);
  const [hidden, setHidden] = useState(false);
  const [error, setError] = useState("");
  const [issuerId, setIssuerId] = useState("");
  const [subject, setSubject] = useState("");
  const [busy, setBusy] = useState(false);
  const base = `/users/${userId}/external-identities`;

  const load = useCallback(() => {
    return apiClient
      .get(base)
      .then((res) => setLinks(res.data?.data || []))
      .catch((err) => {
        if (isEnterpriseFeature(err) || isPermissionDenied(err) || [402, 403].includes(err?.response?.status)) setHidden(true);
        else setError(apiError(err, "Failed to load the user's external identities."));
      });
  }, [base]);

  useEffect(() => {
    load();
    apiClient
      .get("/token-auth/issuers")
      .then((res) => setIssuers(res.data?.data || []))
      .catch(() => setIssuers([]));
  }, [load]);

  if (hidden) return null;

  const link = async () => {
    setBusy(true);
    setError("");
    try {
      await apiClient.post(base, { issuer_id: Number(issuerId), subject: subject.trim() });
      setSubject("");
      await load();
    } catch (err) {
      setError(apiError(err, "Failed to link the subject."));
    }
    setBusy(false);
  };

  const unlink = async (id) => {
    setError("");
    try {
      await apiClient.delete(`${base}/${id}`);
      await load();
    } catch (err) {
      setError(apiError(err, "Failed to unlink the subject."));
    }
  };

  return (
    <Box mt={4} mb={2} data-testid="user-external-identities">
      <Typography variant="h5" sx={{ color: "black", mb: 1 }}>
        External identities
      </Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        A verified token from one of these identity providers acts as this user: their projects, budget and model access.
        The subject is the provider&apos;s stable id for the person (sub, or oid for Entra), never an email.
      </Typography>
      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      {links && (
        <Table size="small" data-testid="user-external-identities-table">
          <TableHead>
            <TableRow>
              <TableCell>Identity provider</TableCell>
              <TableCell>Subject</TableCell>
              <TableCell>How</TableCell>
              <TableCell />
            </TableRow>
          </TableHead>
          <TableBody>
            {links.length === 0 && (
              <TableRow>
                <TableCell colSpan={4}>No external identities</TableCell>
              </TableRow>
            )}
            {links.map((l) => (
              <TableRow key={l.id} data-testid={`external-identity-${l.id}`}>
                <TableCell>{l.issuer_name || `Issuer ${l.issuer_id}`}</TableCell>
                <TableCell>{l.subject}</TableCell>
                <TableCell>{SOURCE_LABELS[l.source] || l.source}</TableCell>
                <TableCell align="right">
                  <IconButton aria-label={`Unlink ${l.subject}`} onClick={() => unlink(l.id)}>
                    <DeleteOutlineIcon />
                  </IconButton>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      <Stack direction="row" spacing={1} sx={{ mt: 2 }} alignItems="flex-start">
        <TextField
          select
          size="small"
          label="Identity provider"
          value={issuerId}
          onChange={(e) => setIssuerId(e.target.value)}
          sx={{ minWidth: 220 }}
        >
          {issuers.map((i) => (
            <MenuItem key={i.id} value={String(i.id)}>
              {i.name}
            </MenuItem>
          ))}
        </TextField>
        <TextField size="small" label="Subject" value={subject} onChange={(e) => setSubject(e.target.value)} />
        <Button variant="outlined" onClick={link} disabled={busy || !issuerId || !subject.trim()}>
          Link
        </Button>
      </Stack>
    </Box>
  );
};

export default UserExternalIdentitiesSection;
