import React from "react";
import { Alert } from "@mui/material";

// DuplicateConnectors warns about connectors that read the same account of a vendor:
// what they import counts more than once.
const DuplicateConnectors = ({ duplicates }) =>
  (duplicates || []).map((d) => (
    <Alert severity="warning" key={`${d.vendor}/${d.connectors.join("/")}`}>
      {`These ${d.vendor_name} connectors read the same account, so its use and costs count more than once: ${d.connectors.join(", ")}. Under Vendor usage, delete all but one. This also deletes what the others imported.`}
    </Alert>
  ));

export default DuplicateConnectors;
