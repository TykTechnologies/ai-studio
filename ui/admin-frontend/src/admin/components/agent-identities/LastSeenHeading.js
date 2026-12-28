import React from "react";
import { LAST_SEEN_DAYS } from "../../services/agentIdentityService";
import HeadingWithHelp from "./HeadingWithHelp";

// Which calls the API counts (analytics.GetAppsLastSeen).
export const LAST_SEEN_HELP = `The latest model call, or MCP call through a Tyk Gateway, in the last ${LAST_SEEN_DAYS} days. Calls to AI Studio's tools and data sources don't count.`;

/** "Last seen" as a column heading or field label, with the calls it counts. */
const LastSeenHeading = () => <HeadingWithHelp label="Last seen" help={LAST_SEEN_HELP} iconLabel="About last seen" />;

export default LastSeenHeading;
