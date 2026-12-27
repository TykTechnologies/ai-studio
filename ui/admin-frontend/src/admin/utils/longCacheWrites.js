// A vendor has one long prompt cache lifetime with its own write price, kept in
// cache_write_1h_pt: 1 hour for Anthropic and Bedrock, 12 hours for OpenAI.
const LONG_CACHE_WRITES = {
  anthropic: { lifetime: "1 Hour", text: "1-hour", rate: "2x" },
  bedrock: { lifetime: "1 Hour", text: "1-hour", rate: "2x" },
  openai: { lifetime: "12 Hours", text: "12-hour", rate: "2.5x" },
};

/** The label of the price of long cache writes for a vendor. */
export const longCacheWriteLabel = (vendor) =>
  `Cost per Million Cache Write Tokens, ${LONG_CACHE_WRITES[vendor]?.lifetime || "1 Hour"}`;

/** What the price of long cache writes is for. */
export const longCacheWriteTooltip = (vendor) => {
  const long = LONG_CACHE_WRITES[vendor];
  return long
    ? `The cost per million tokens written to the cache for ${long.lifetime.toLowerCase()} (${long.rate} the input price). At 0, they are billed at the cache write price.`
    : "The cost per million tokens written to the cache for 1 hour (Anthropic and Bedrock) or 12 hours (OpenAI). At 0, they are billed at the cache write price.";
};

/** What an unset price of long cache writes does; empty for a vendor without them. */
export const longCacheWriteUnset = (vendor) => {
  const long = LONG_CACHE_WRITES[vendor];
  return long
    ? `Not set: ${long.text} cache writes are billed at the cache write price, so their recorded cost is too low.`
    : "";
};
