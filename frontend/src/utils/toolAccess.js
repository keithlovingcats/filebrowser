import { getters, state } from "@/store/index.ts";
import { tools } from "@/utils/constants.ts";
import { getObjectProperty } from "@/utils/object.js";

export function toolIdFromPath(path) {
  const tool = tools().find((entry) => entry.path === path);
  return tool?.id || null;
}

function policyItemFor(toolId, policyItems) {
  if (!Array.isArray(policyItems)) {
    return null;
  }
  return policyItems.find((entry) => entry?.toolId === toolId) || null;
}

export function resolveHasToolAccess(toolId, {
  user = state.user,
  policyItems = state.toolAccessDefaultsPolicy?.items,
  isAdmin = getters.isAdmin(),
} = {}) {
  if (!toolId) {
    return false;
  }
  if (isAdmin) {
    return true;
  }
  // Admin-only tools stay hidden from everyone else, whatever the policy says.
  if (catalogToolById(toolId)?.adminOnly) {
    return false;
  }
  const policyItem = policyItemFor(toolId, policyItems);
  if (policyItem?.enforced) {
    return !!policyItem.enabled;
  }
  const userValue = getObjectProperty(user?.toolAccess, toolId);
  if (typeof userValue === "boolean") {
    return userValue;
  }
  if (policyItem) {
    return !!policyItem.enabled;
  }
  return true;
}

export function hasToolAccess(toolId) {
  return resolveHasToolAccess(toolId);
}

export function isToolEnforced(toolId, policyItems = state.toolAccessDefaultsPolicy?.items) {
  const item = policyItemFor(toolId, policyItems);
  return !!item?.enforced;
}

export function availableTools() {
  return tools().filter((tool) => hasToolAccess(tool.id));
}

/**
 * Tools that have their own sidebar entry (Tool.sidebar) and that the user may
 * open; admin-only ones are filtered out here, so non-admins never see them.
 */
export function sidebarDefaultTools(isAdmin = getters.isAdmin()) {
  return tools().filter((tool) => tool.sidebar && resolveHasToolAccess(tool.id, { isAdmin }));
}

/**
 * The sidebar's link list with the tools that have their own entry appended,
 * unless the list already contains them. Applied to customized links too: the
 * entry must not disappear just because a user edited their sidebar.
 */
export function withSidebarTools(links, sidebarTools = sidebarDefaultTools()) {
  const base = Array.isArray(links) ? links : [];
  const present = new Set(
    base
      .filter((link) => link?.category === "tool")
      .map((link) => String(link.target || "").split(/[?#]/)[0])
  );
  const out = [...base];
  for (const tool of sidebarTools) {
    if (!present.has(tool.path)) {
      out.push({ name: tool.name, category: "tool", target: tool.path, icon: tool.icon });
    }
  }
  return out;
}

export function catalogToolById(toolId) {
  return tools().find((tool) => tool.id === toolId) || null;
}

export function hasAnyToolAccess() {
  return availableTools().length > 0;
}

export function toolAccessPolicyItems() {
  const items = state.toolAccessDefaultsPolicy?.items;
  return Array.isArray(items) ? items : [];
}

export function normalizeUserToolAccess(toolAccess = {}, policyItems = []) {
  const normalized = {};
  const items = Array.isArray(policyItems) ? policyItems : [];
  for (const tool of tools()) {
    // Admin-only tools are not governed by tool access (see
    // resolveHasToolAccess): never put them into a per-user map, or every
    // user save fails on the backend's tool-id validation.
    if (tool.adminOnly) continue;
    const policyItem = policyItemFor(tool.id, items);
    if (policyItem?.enforced) {
      normalized[tool.id] = !!policyItem.enabled;
      continue;
    }
    const userValue = getObjectProperty(toolAccess, tool.id);
    if (typeof userValue === "boolean") {
      normalized[tool.id] = userValue;
      continue;
    }
    normalized[tool.id] = policyItem ? !!policyItem.enabled : true;
  }
  return normalized;
}
