import React, { useState, useEffect, useCallback } from 'react';
import {
  Box,
  Typography,
  Table,
  TableBody,
  TableHead,
  TableRow,
  Chip,
  IconButton,
  Alert,
  CircularProgress,
  Dialog,
  DialogTitle,
  DialogContent,
  DialogActions,
  Button,
  TextField,
} from '@mui/material';
import { Add as AddIcon, ContentCopy as ContentCopyIcon } from '@mui/icons-material';
import edgeGatewayService from '../../services/edgeGatewayService';
import useSystemFeatures from '../../hooks/useSystemFeatures';
import { usePermissions } from '../../context/PermissionsContext';
import { P } from '../../rbac/permissions';
import { copyToClipboard } from '../../utils/clipboardUtils';
import {
  PrimaryButton,
  DangerOutlineButton,
  StyledPaper,
  StyledTableCell,
  StyledTableHeaderCell,
  StyledTableRow,
} from '../../styles/sharedStyles';

const formatTime = (t) => (t ? new Date(t).toLocaleString() : 'Never');

/**
 * Edge Gateways > Tokens: the namespace-bound tokens edges connect with
 * (EDGE_AUTH_TOKEN). A new token is shown once; tokens are listed by prefix
 * and can be revoked. Community Edition has the default namespace only.
 */
const EdgeTokenList = () => {
  const { features } = useSystemFeatures();
  const multiTenant = !!features.hub_spoke_multi_tenant;
  const { can } = usePermissions();
  const canManage = can(P.EDGES_EXECUTE);

  const [tokens, setTokens] = useState([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState(null);

  const [createOpen, setCreateOpen] = useState(false);
  const [name, setName] = useState('');
  const [namespace, setNamespace] = useState('');
  const [busy, setBusy] = useState(false);
  const [dialogError, setDialogError] = useState(null);
  const [plaintext, setPlaintext] = useState(null);
  const [copied, setCopied] = useState(false);

  const [revoking, setRevoking] = useState(null);

  const fetchTokens = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      setTokens(await edgeGatewayService.listEdgeTokens());
    } catch (err) {
      setError(err.message);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    fetchTokens();
  }, [fetchTokens]);

  const openCreate = () => {
    setName('');
    setNamespace('');
    setDialogError(null);
    setCreateOpen(true);
  };

  const handleCreate = async () => {
    setBusy(true);
    setDialogError(null);
    try {
      const { token } = await edgeGatewayService.createEdgeToken({
        name: name.trim(),
        namespace: multiTenant ? namespace.trim() : '',
      });
      setCreateOpen(false);
      setCopied(false);
      setPlaintext(token);
      fetchTokens();
    } catch (err) {
      setDialogError(err.message);
    } finally {
      setBusy(false);
    }
  };

  const handleRevoke = async () => {
    setBusy(true);
    setDialogError(null);
    try {
      await edgeGatewayService.revokeEdgeToken(revoking.id);
      setRevoking(null);
      fetchTokens();
    } catch (err) {
      setDialogError(err.message);
    } finally {
      setBusy(false);
    }
  };

  const columnCount = 6 + (multiTenant ? 1 : 0);

  return (
    <Box>
      <Box display="flex" justifyContent="space-between" alignItems="center" mb={2} gap={2}>
        <Typography variant="body2" color="textSecondary">
          Edge gateways connect to this hub with a token set as EDGE_AUTH_TOKEN.
          {multiTenant && ' Each token is bound to one namespace: the edge gets that namespace’s configuration only.'}
        </Typography>
        {canManage && (
          <PrimaryButton variant="contained" startIcon={<AddIcon />} onClick={openCreate} data-testid="edge-token-create">
            Create Token
          </PrimaryButton>
        )}
      </Box>

      {plaintext && (
        <Alert severity="warning" sx={{ mb: 2 }} onClose={() => setPlaintext(null)} data-testid="edge-token-plaintext">
          <Typography variant="body2" sx={{ mb: 1 }}>
            Copy this token now. It is shown only once and cannot be retrieved later.
          </Typography>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
            <Box
              component="code"
              data-testid="edge-token-plaintext-value"
              sx={{ fontFamily: 'monospace', wordBreak: 'break-all', fontSize: 13 }}
            >
              {plaintext}
            </Box>
            <IconButton
              size="small"
              aria-label="Copy token"
              onClick={() => copyToClipboard(plaintext, 'Edge token', () => setCopied(true))}
            >
              <ContentCopyIcon fontSize="small" />
            </IconButton>
            {copied && <Typography variant="caption">Copied</Typography>}
          </Box>
        </Alert>
      )}

      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}

      {loading && !tokens.length ? (
        <Box display="flex" justifyContent="center" p={4}>
          <CircularProgress />
        </Box>
      ) : (
        <StyledPaper>
          <Table>
            <TableHead>
              <TableRow>
                <StyledTableHeaderCell>Name</StyledTableHeaderCell>
                {multiTenant && <StyledTableHeaderCell>Namespace</StyledTableHeaderCell>}
                <StyledTableHeaderCell>Token</StyledTableHeaderCell>
                <StyledTableHeaderCell>Created</StyledTableHeaderCell>
                <StyledTableHeaderCell>Last Used</StyledTableHeaderCell>
                <StyledTableHeaderCell>Status</StyledTableHeaderCell>
                <StyledTableHeaderCell align="right">Actions</StyledTableHeaderCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {tokens.length === 0 ? (
                <TableRow>
                  <StyledTableCell colSpan={columnCount} align="center">
                    <Typography variant="body2" color="textSecondary" py={4}>
                      No edge tokens
                    </Typography>
                  </StyledTableCell>
                </TableRow>
              ) : (
                tokens.map((t) => (
                  <StyledTableRow key={t.id} data-testid="edge-token-row">
                    <StyledTableCell>{t.name}</StyledTableCell>
                    {multiTenant && (
                      <StyledTableCell>
                        <Chip label={t.namespace} size="small" variant="outlined" />
                      </StyledTableCell>
                    )}
                    <StyledTableCell>
                      <Box component="code" sx={{ fontFamily: 'monospace', fontSize: 13 }}>
                        {t.prefix}_…
                      </Box>
                    </StyledTableCell>
                    <StyledTableCell>{formatTime(t.createdAt)}</StyledTableCell>
                    <StyledTableCell>{formatTime(t.lastUsedAt)}</StyledTableCell>
                    <StyledTableCell>
                      {t.revokedAt ? (
                        <Chip label="Revoked" size="small" color="default" title={formatTime(t.revokedAt)} />
                      ) : (
                        <Chip label="Active" size="small" color="success" variant="outlined" />
                      )}
                    </StyledTableCell>
                    <StyledTableCell align="right">
                      {canManage && !t.revokedAt && (
                        <DangerOutlineButton
                          size="small"
                          onClick={() => {
                            setDialogError(null);
                            setRevoking(t);
                          }}
                          data-testid="edge-token-revoke"
                        >
                          Revoke
                        </DangerOutlineButton>
                      )}
                    </StyledTableCell>
                  </StyledTableRow>
                ))
              )}
            </TableBody>
          </Table>
        </StyledPaper>
      )}

      <Dialog open={createOpen} onClose={() => !busy && setCreateOpen(false)} maxWidth="sm" fullWidth>
        <DialogTitle>Create Edge Token</DialogTitle>
        <DialogContent>
          <TextField
            label="Name"
            value={name}
            onChange={(e) => setName(e.target.value)}
            fullWidth
            margin="normal"
            required
            inputProps={{ maxLength: 200, 'data-testid': 'edge-token-name' }}
          />
          {multiTenant && (
            <TextField
              label="Namespace"
              value={namespace}
              onChange={(e) => setNamespace(e.target.value)}
              fullWidth
              margin="normal"
              helperText="Leave empty for the default namespace."
              inputProps={{ maxLength: 64, 'data-testid': 'edge-token-namespace' }}
            />
          )}
          {dialogError && (
            <Alert severity="error" sx={{ mt: 2 }}>
              {dialogError}
            </Alert>
          )}
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setCreateOpen(false)} disabled={busy}>
            Cancel
          </Button>
          <Button onClick={handleCreate} variant="contained" disabled={busy || !name.trim()} data-testid="edge-token-create-submit">
            Create
          </Button>
        </DialogActions>
      </Dialog>

      <Dialog open={!!revoking} onClose={() => !busy && setRevoking(null)} maxWidth="sm" fullWidth>
        <DialogTitle>Revoke Edge Token</DialogTitle>
        <DialogContent>
          <Typography variant="body1" paragraph>
            Revoke <strong>{revoking?.name}</strong> ({revoking?.prefix}_…)?
          </Typography>
          <Alert severity="warning">
            Edges using this token are disconnected at their next heartbeat and cannot reconnect with it.
            This cannot be undone.
          </Alert>
          {dialogError && (
            <Alert severity="error" sx={{ mt: 2 }}>
              {dialogError}
            </Alert>
          )}
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setRevoking(null)} disabled={busy}>
            Cancel
          </Button>
          <Button onClick={handleRevoke} variant="contained" color="error" disabled={busy} data-testid="edge-token-revoke-confirm">
            Revoke
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  );
};

export default EdgeTokenList;
