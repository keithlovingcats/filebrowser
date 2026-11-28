// Helpers for the ".partNNNN" files the staged download tool produces
// (FR-20): a file named "<base>.part0007" is part 7 of "<base>".

const PART_SUFFIX = /\.part(\d{4})$/i;

/** @typedef {{ name?: string, path?: string, source?: string }} PartLikeItem */

/**
 * Splits a part file name into its base name and 1-based index.
 * @param {string} name
 * @returns {{ base: string, index: number } | null} null when name is not a part file
 */
export function parsePartName(name) {
  const match = PART_SUFFIX.exec(String(name || ""));
  if (!match) {
    return null;
  }
  return { base: name.slice(0, match.index), index: Number.parseInt(match[1], 10) };
}

/**
 * Groups the part files among listing items by base name.
 * The backend requires parts to be numbered 1..N without gaps (FR-21), so
 * each group also lists the numbers that are missing between 1 and the
 * highest one found.
 * @param {PartLikeItem[]} items listing items (files only)
 * @returns {{ base: string, index: number, item: PartLikeItem }[]} flat, sorted list of parts
 */
export function describeParts(items) {
  return (Array.isArray(items) ? items : [])
    .map((item) => ({ item, ...parsePartName(item?.name) }))
    .filter((part) => part.base !== undefined && part.index > 0)
    .sort((a, b) => a.base.localeCompare(b.base) || a.index - b.index);
}

/**
 * @param {PartLikeItem[]} items listing items (files only)
 * @returns {{ base: string, parts: PartLikeItem[], missing: string[] }[]} one entry per base name, sorted by name
 */
export function groupParts(items) {
  const groups = new Map();
  for (const part of describeParts(items)) {
    if (!groups.has(part.base)) {
      groups.set(part.base, []);
    }
    groups.get(part.base).push(part);
  }
  const out = [];
  for (const [base, parts] of groups) {
    const have = new Set(parts.map((part) => part.index));
    const missing = [];
    for (let i = 1; i <= parts.at(-1).index; i++) {
      if (!have.has(i)) {
        missing.push(String(i).padStart(4, "0"));
      }
    }
    out.push({ base, parts: parts.map((part) => part.item), missing });
  }
  return out;
}
