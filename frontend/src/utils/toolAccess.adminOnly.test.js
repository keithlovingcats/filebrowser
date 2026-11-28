import { describe, expect, it, vi } from "vitest";

// The global test setup mocks @/utils/constants without a tool catalog, so
// provide a minimal one here. That keeps the admin-only rule under test
// isolated from i18n and the real catalog.
vi.mock("@/utils/constants.ts", () => ({
  globalVars: { baseURL: "/files/" },
  baseURL: "/files/",
  tools: () => [
    { id: "fileWatcher", name: "fw", description: "", icon: "", path: "/tools/fileWatcher", component: "FileWatcher" },
    {
      id: "relayDownload",
      name: "rd",
      description: "",
      icon: "",
      path: "/tools/relayDownload",
      component: "RelayDownload",
      adminOnly: true,
    },
  ],
}));
vi.mock("@/store/index.ts", () => ({
  state: { user: {}, toolAccessDefaultsPolicy: { items: [] } },
  getters: { isAdmin: () => false },
}));

import { availableTools, normalizeUserToolAccess, resolveHasToolAccess } from "./toolAccess.js";

describe("admin-only tools", () => {
  it("are visible to admins", () => {
    expect(resolveHasToolAccess("relayDownload", { isAdmin: true })).toBe(true);
  });

  it("never land in a per-user toolAccess map", () => {
    // The backend rejects unknown tool ids with a 400, and the policy does
    // not govern admin-only tools, so the normalized map must not carry it.
    expect(normalizeUserToolAccess({}, [])).not.toHaveProperty("relayDownload");
    expect(
      normalizeUserToolAccess({ relayDownload: true, fileWatcher: false }, [])
    ).toEqual({ fileWatcher: false });
    const enforced = [{ toolId: "relayDownload", enabled: true, enforced: true }];
    expect(normalizeUserToolAccess({}, enforced)).not.toHaveProperty("relayDownload");
  });

  it("are hidden from everyone else, even when a policy enables them", () => {
    expect(resolveHasToolAccess("relayDownload", { isAdmin: false })).toBe(false);
    const enabledPolicy = [{ toolId: "relayDownload", enabled: true, enforced: true }];
    expect(resolveHasToolAccess("relayDownload", { isAdmin: false, policyItems: enabledPolicy })).toBe(false);
    // A per-user grant cannot override it either.
    expect(resolveHasToolAccess("relayDownload", { isAdmin: false, user: { toolAccess: { relayDownload: true } } })).toBe(false);
  });

  it("leave the default behaviour of other tools untouched", () => {
    expect(resolveHasToolAccess("fileWatcher", { isAdmin: false })).toBe(true);
    expect(resolveHasToolAccess("fileWatcher", { isAdmin: false, user: { toolAccess: { fileWatcher: false } } })).toBe(false);
  });

  it("do not show up in the tool list for non-admins", () => {
    const ids = availableTools().map((tool) => tool.id);
    expect(ids).not.toContain("relayDownload");
    expect(ids).toContain("fileWatcher");
  });
});
