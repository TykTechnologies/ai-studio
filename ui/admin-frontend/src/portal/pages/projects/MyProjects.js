import React, { useCallback, useEffect, useState } from "react";
import { useNavigate } from "react-router-dom";
import {
  Alert,
  Box,
  Button,
  Card,
  CardActions,
  CardContent,
  Chip,
  CircularProgress,
  Container,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  Typography,
} from "@mui/material";
import PersonalKeyPanel from "../../components/projects/PersonalKeyPanel";
import {
  assetName,
  formatAllocation,
  formatDate,
  membershipLabel,
  usableAssets,
} from "../../components/projects/projectFormat";
import { formatCurrencySpend, formatMoney } from "../../utils/currency";
import {
  acceptInvite,
  declineInvite,
  errorText,
  getMyProjectUsage,
  listMyInvites,
  listMyProjects,
  notifyInvitesChanged,
} from "../../services/projectsPortalService";

// "my spend vs my allocation this period" from GET /common/projects/:id/usage.
export const spendVsAllocation = (usage) => {
  const u = usage?.usage;
  if (!u) return "—";
  const noLimit = u.monthly_budget === null || u.monthly_budget === undefined;
  const spent = !usage.spend_tracked
    ? "—"
    : u.mixed_currency_spend
      ? formatCurrencySpend(u.mixed_currency_spend)
      : formatMoney(u.current_spend, u.currency);
  return noLimit ? `${spent} (no limit)` : `${spent} of ${formatAllocation(u.monthly_budget, u.currency)}`;
};

const InviteCard = ({ invite, onJoin, onDecline, busy }) => (
  <Card variant="outlined" sx={{ mb: 2 }} data-testid={`invite-${invite.id}`}>
    <CardContent>
      <Typography variant="h6">{invite.project_name}</Typography>
      <Typography variant="body2" color="text.secondary">
        Budget code {invite.budget_code} · Invited by {invite.invited_by_name || "an administrator"}
      </Typography>
      <Box sx={{ display: "flex", gap: 4, flexWrap: "wrap", mt: 1.5 }}>
        <Box>
          <Typography variant="caption" color="text.secondary">
            Your allocation
          </Typography>
          <Typography variant="body2">
            {invite.allocation === null || invite.allocation === undefined
              ? "The project's default"
              : formatMoney(invite.allocation)}
          </Typography>
        </Box>
        <Box>
          <Typography variant="caption" color="text.secondary">
            Expires
          </Typography>
          <Typography variant="body2">{formatDate(invite.expires_at)}</Typography>
        </Box>
      </Box>
      <Typography variant="caption" color="text.secondary" component="div" sx={{ mt: 1.5 }}>
        What you can use
      </Typography>
      <Box sx={{ display: "flex", gap: 1, flexWrap: "wrap", mt: 0.5 }}>
        {usableAssets(invite.assets).length === 0 && <Typography variant="body2">Nothing yet</Typography>}
        {usableAssets(invite.assets).map((a) => (
          <Chip key={`${a.type}-${a.id}`} size="small" label={assetName(a)} />
        ))}
      </Box>
    </CardContent>
    <CardActions>
      <Button variant="contained" onClick={() => onJoin(invite)} disabled={busy}>
        Join
      </Button>
      <Button onClick={() => onDecline(invite)} disabled={busy}>
        Decline
      </Button>
    </CardActions>
  </Card>
);

/**
 * Portal Projects: the user's pending invites, their projects and, when they
 * may have one, their personal key (DESIGN section 11).
 */
const MyProjects = () => {
  const navigate = useNavigate();
  const [invites, setInvites] = useState([]);
  const [projects, setProjects] = useState([]);
  const [usage, setUsage] = useState({});
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);

  const load = useCallback(async () => {
    try {
      const [inv, mine] = await Promise.all([listMyInvites(), listMyProjects()]);
      setInvites(inv);
      setProjects(mine);
      const results = await Promise.allSettled(mine.map((mp) => getMyProjectUsage(mp.project.id)));
      const byProject = {};
      results.forEach((r, i) => {
        if (r.status === "fulfilled") byProject[mine[i].project.id] = r.value;
      });
      setUsage(byProject);
    } catch (e) {
      setError(errorText(e, "Could not load your projects"));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  const join = async (invite) => {
    setBusy(true);
    setError(null);
    try {
      const mp = await acceptInvite(invite.id);
      notifyInvitesChanged();
      navigate(`/portal/projects/${mp?.project?.id ?? invite.project_id}`);
    } catch (e) {
      setError(errorText(e, "Could not join the project"));
      setBusy(false);
      load();
    }
  };

  const decline = async (invite) => {
    setBusy(true);
    setError(null);
    try {
      await declineInvite(invite.id);
      notifyInvitesChanged();
    } catch (e) {
      setError(errorText(e, "Could not decline the invite"));
    } finally {
      setBusy(false);
      load();
    }
  };

  if (loading) {
    return (
      <Box sx={{ display: "flex", justifyContent: "center", mt: 6 }}>
        <CircularProgress />
      </Box>
    );
  }

  return (
    <Container maxWidth="lg" sx={{ py: 3 }}>
      <Typography variant="h4" gutterBottom>
        Projects
      </Typography>
      {error && (
        <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError(null)}>
          {error}
        </Alert>
      )}

      {invites.length > 0 && (
        <Box sx={{ mb: 4 }}>
          <Typography variant="h5" gutterBottom>
            Invites
          </Typography>
          {invites.map((inv) => (
            <InviteCard key={inv.id} invite={inv} onJoin={join} onDecline={decline} busy={busy} />
          ))}
        </Box>
      )}

      <Typography variant="h5" gutterBottom>
        My projects
      </Typography>
      {projects.length === 0 ? (
        <Typography variant="body2" color="text.secondary" sx={{ mb: 3 }}>
          You are not in any project yet. When someone invites you, the invite shows here.
        </Typography>
      ) : (
        <Table size="small" sx={{ mb: 4 }}>
          <TableHead>
            <TableRow>
              <TableCell>Project</TableCell>
              <TableCell>Budget code</TableCell>
              <TableCell>My spend this period</TableCell>
              <TableCell>Status</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {projects.map((mp) => (
              <TableRow
                key={mp.project.id}
                hover
                sx={{ cursor: "pointer" }}
                onClick={() => navigate(`/portal/projects/${mp.project.id}`)}
              >
                <TableCell>{mp.project.attributes.name}</TableCell>
                <TableCell>{mp.project.attributes.budget_code}</TableCell>
                <TableCell>{spendVsAllocation(usage[mp.project.id])}</TableCell>
                <TableCell>
                  <Chip size="small" label={membershipLabel(mp)} color={membershipLabel(mp) === "Active" ? "success" : "default"} />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}

      <PersonalKeyPanel myProjects={projects} />
    </Container>
  );
};

export default MyProjects;
