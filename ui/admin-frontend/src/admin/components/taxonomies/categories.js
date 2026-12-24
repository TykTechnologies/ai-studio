// What the pages know of a taxonomy's categories. The API has the last word.

export const TAXONOMIES_PATH = "/admin/context-ledger/taxonomies";

export const NEW_TRAFFIC_TEXT = "A new version applies to new traffic. Past sessions keep their version.";

// Studio's own categories have the numbers below this one
// (contextledger.FirstCustomCategory). A new category has no number yet.
const FIRST_CUSTOM = 1000;

/** Studio's own categories can be renamed, but every version needs them. */
export const isStarter = (c) => c.id > 0 && c.id < FIRST_CUSTOM;

// Content that nothing placed: no category can be part of these.
const isOutcome = (key) => key === "unclassified" || key.startsWith("unclassified.");

// The gateway never asks the classifier about these.
const NEVER_ASKED = ["answer", "reasoning", "tool_call", "client_metadata", "user_input.attachment"];

const byKey = (categories) => new Map(categories.map((c) => [c.key, c]));

/** The categories with { depth }, each below the one it is part of. */
export const asTree = (categories) => {
  const out = [];
  const add = (parent, depth) =>
    categories
      .filter((c) => c.parent === parent)
      .forEach((c) => {
        out.push({ ...c, depth });
        add(c.key, depth + 1);
      });
  add("", 0);
  return out;
};

/** The keys of a category and everything below it. */
const withBelow = (categories, key) => {
  const keys = new Set([key]);
  let size;
  do {
    size = keys.size;
    categories.forEach((c) => keys.has(c.parent) && keys.add(c.key));
  } while (keys.size > size);
  return keys;
};

/** The categories that the one with this key ("" for a new one) can be part of. */
export const possibleParents = (categories, key) => {
  const below = key ? withBelow(categories, key) : new Set();
  return asTree(categories).filter((c) => !isOutcome(c.key) && !below.has(c.key));
};

/** The categories without this one; those directly below it move up. */
export const without = (categories, removed) =>
  categories
    .filter((c) => c.key !== removed.key)
    .map((c) => (c.parent === removed.key ? { ...c, parent: removed.parent } : c));

/** What fills an added category that is part of parent. */
export const filledByText = (categories, parent) => {
  const all = byKey(categories);
  let at = all.get(parent);
  while (at && !isStarter(at)) at = all.get(at.parent);
  if (at && NEVER_ASKED.includes(at.key)) {
    return `The classifier never gets content of “${at.name}”, so this category is never filled.`;
  }
  return "Only a classifier model fills an added category. Without one, the content stays where the rules place it.";
};

/** A key for a new category, from its name. */
export const suggestKey = (name, parent) => {
  const own = name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "_")
    .replace(/^_+|_+$/g, "");
  return own && parent ? `${parent}.${own}` : own;
};
