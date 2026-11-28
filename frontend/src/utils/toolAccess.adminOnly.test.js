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
      sidebar: true,
    },
  ],
}));
vi.mock("@/store/index.ts", () => ({
  state: { user: {}, toolAccessDefaultsPolicy: { items: [] } },
  getters: { isAdmin: () => false },
}));

import { availableTools, normalizeUserToolAccess, resolveHasToolAccess, sidebarDefaultTools, withSidebarTools } from "./toolAccess.js";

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

  it("live in the sidebar for admins, next to default or customized links alike", () => {
    expect(sidebarDefaultTools(true).map((tool) => tool.id)).toEqual(["relayDownload"]);
    expect(sidebarDefaultTools(false).map((tool) => tool.id)).toEqual([]);
    // A user who customized their sidebar (e.g. only added the Tools hub) still
    // gets the entry appended; it is never duplicated; non-admins get nothing.
    const custom = [{ name: "Tools", category: "tool", target: "/tools", icon: "build" }];
    const links = withSidebarTools(custom, sidebarDefaultTools(true));
    expect(links.slice(0, 1)).toEqual(custom);
    expect(links[1]).toMatchObject({ name: "rd", category: "tool", target: "/tools/relayDownload", icon: "" });
    expect(withSidebarTools(links, sidebarDefaultTools(true))).toHaveLength(2);
    expect(withSidebarTools(custom, sidebarDefaultTools(false))).toEqual(custom);
    expect(withSidebarTools(undefined, [])).toEqual([]);
  });
});
