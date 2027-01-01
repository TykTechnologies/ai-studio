import React, { useState } from "react";
import {
  Alert,
  Box,
  Button,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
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
import ConfirmationDialog from "../common/ConfirmationDialog";
import Section from "../common/Section";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { formatMoney } from "../coding-agents/format";
import { deleteSeatPrice, listSeatPrices, setSeatPrice } from "../../services/developerCostsService";
import { errorDetail } from "../../services/teamBudgetsService";
import { PrimaryButton } from "../../styles/sharedStyles";

const today = () => new Date().toISOString().slice(0, 10);

const PriceDialog = ({ vendors, price, onClose, onSaved }) => {
  // A price is stored by vendor and day: with another one, it would be a second price.
  const exists = price.id !== undefined;
  const [input, setInput] = useState({
    vendor: price.vendor || vendors[0]?.id || "",
    valid_from: price.valid_from || `${today().slice(0, 7)}-01`,
    price: price.price === undefined ? "" : String(price.price),
    currency: price.currency || "USD",
    seats: price.seats === undefined ? "" : String(price.seats),
  });
  const note = vendors.find((v) => v.id === input.vendor)?.note;
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const set = (field) => (e) => setInput({ ...input, [field]: e.target.value });

  const save = async (e) => {
    e.preventDefault();
    if (!input.valid_from || !input.price.trim() || !input.seats.trim()) {
      setError("Enter a day, a price and the number of seats.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await setSeatPrice({
        ...input,
        currency: input.currency.trim().toUpperCase(),
        price: Number(input.price),
        seats: Number(input.seats),
      });
      onSaved();
    } catch (err) {
      setError(errorDetail(err, "The price could not be saved."));
      setBusy(false);
    }
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <form onSubmit={save} noValidate>
        <DialogTitle>Seat price</DialogTitle>
        <DialogContent>
          <Stack spacing={2} sx={{ mt: 1 }}>
            {error && <Alert severity="error">{error}</Alert>}
            <TextField select label="Vendor" value={input.vendor} onChange={set("vendor")} disabled={exists}>
              {vendors.map((v) => (
                <MenuItem key={v.id} value={v.id}>
                  {v.name}
                </MenuItem>
              ))}
            </TextField>
            {note && <Alert severity="info">{note}</Alert>}
            <TextField
              label="From"
              type="date"
              value={input.valid_from}
              onChange={set("valid_from")}
              disabled={exists}
              InputLabelProps={{ shrink: true }}
              helperText={
                exists
                  ? "To change the vendor or the day, delete this price and add another one."
                  : "Applies from this day until the next price of the vendor. A price for the same day is replaced."
              }
            />
            <TextField label="Price of a seat per month" type="number" inputProps={{ min: 0, step: "any" }} value={input.price} onChange={set("price")} />
            <TextField label="Currency" value={input.currency} onChange={set("currency")} helperText="A code of three letters, such as USD." />
            <TextField
              label="Seats"
              type="number"
              inputProps={{ min: 0, step: 1 }}
              value={input.seats}
              onChange={set("seats")}
              helperText="How many you pay for. Enter 0 if you have none from this day on."
            />
          </Stack>
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <PrimaryButton type="submit" disabled={busy}>
            Save
          </PrimaryButton>
        </DialogActions>
      </form>
    </Dialog>
  );
};

// SeatPrices is what an administrator says the seats of vendors cost that report it
// nowhere (TAS-116).
const SeatPrices = ({ canWrite, canDelete }) => {
  const { data, error, reload } = useLoaded(listSeatPrices);
  const [editing, setEditing] = useState(null);
  const [removing, setRemoving] = useState(null);
  const [failed, setFailed] = useState("");
  const names = Object.fromEntries((data?.vendors || []).map((v) => [v.id, v.name]));

  const nameOf = (p) => `${names[p.vendor] || p.vendor} from ${p.valid_from}`;

  const remove = async () => {
    setRemoving(null);
    setFailed("");
    try {
      await deleteSeatPrice(removing.id);
      await reload();
    } catch (err) {
      setFailed(errorDetail(err, "The price could not be deleted."));
    }
  };

  return (
    <Section title="Seat prices">
      <Stack spacing={2}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          These vendors do not report what their seats cost. Enter it here to see it in Developer costs. Everyone who was
          active at the vendor in a month counts with one seat, and the rest shows as seats without a known user. If a
          vendor such as Anthropic does not report who uses a seat, all of it does.
        </Typography>
        {error && <Alert severity="error">{errorDetail(error, "The seat prices could not be loaded.")}</Alert>}
        {failed && <Alert severity="error">{failed}</Alert>}
        {!data && !error && <CircularProgress size={24} />}
        {data?.data.length > 0 && (
          <Table size="small" aria-label="Seat prices">
            <TableHead>
              <TableRow>
                <TableCell>Vendor</TableCell>
                <TableCell>From</TableCell>
                <TableCell align="right">Seats</TableCell>
                <TableCell align="right">Price per month</TableCell>
                {(canWrite || canDelete) && <TableCell align="right">Actions</TableCell>}
              </TableRow>
            </TableHead>
            <TableBody>
              {data.data.map((p) => {
                const name = nameOf(p);
                return (
                  <TableRow key={p.id}>
                    <TableCell>{names[p.vendor] || p.vendor}</TableCell>
                    <TableCell>{p.valid_from}</TableCell>
                    <TableCell align="right">{p.seats.toLocaleString()}</TableCell>
                    <TableCell align="right">{formatMoney(p.price, p.currency)}</TableCell>
                    {(canWrite || canDelete) && (
                      <TableCell align="right">
                        {canWrite && (
                          <Button size="small" onClick={() => setEditing(p)} aria-label={`Edit the price of ${name}`}>
                            Edit
                          </Button>
                        )}
                        {canDelete && (
                          <Button size="small" color="error" onClick={() => setRemoving(p)} aria-label={`Delete the price of ${name}`}>
                            Delete
                          </Button>
                        )}
                      </TableCell>
                    )}
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
        {data && canWrite && (
          <Box>
            <Button variant="outlined" onClick={() => setEditing({})}>
              Add seat price
            </Button>
          </Box>
        )}
      </Stack>
      <ConfirmationDialog
        open={Boolean(removing)}
        title="Delete this seat price?"
        message={
          removing
            ? `This is the price of ${nameOf(removing)}. Without it, the vendor's earlier price applies until the next one. If there is no earlier price, the seats of those days cost nothing. This also changes the costs of past months.`
            : ""
        }
        buttonLabel="Delete seat price"
        onConfirm={remove}
        onCancel={() => setRemoving(null)}
        iconName="triangle-exclamation"
        iconColor="background.buttonCritical"
        titleColor="text.criticalDefault"
        backgroundColor="background.surfaceCriticalDefault"
        borderColor="border.criticalDefaultSubdue"
        primaryButtonComponent="danger"
      />
      {editing && (
        <PriceDialog
          vendors={data.vendors}
          price={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            reload();
          }}
        />
      )}
    </Section>
  );
};

export default SeatPrices;
