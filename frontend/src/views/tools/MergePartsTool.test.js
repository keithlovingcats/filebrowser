import { createApp, nextTick } from "vue";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const { resourcesApi, mutations, store } = vi.hoisted(() => {
  const mockStore = {
    state: {
      req: { source: "vps", path: "/relay/" },
      sources: { current: "vps", info: { vps: {}, local: {} } },
    },
  };
  return { resourcesApi: { fetchFiles: vi.fn() }, mutations: { showPrompt: vi.fn() }, store: mockStore };
});
vi.mock("@/api/index.js", () => ({ resourcesApi }));
vi.mock("@/store/index.ts", () => ({ state: store.state, mutations }));

import MergePartsTool from "./MergePartsTool.vue";

let app;
let root;
const text = () => root.textContent;
const button = (label) => [...root.querySelectorAll("button")].find((b) => b.textContent.trim() === label);
const click = async (el) => {
  el.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  await nextTick();
  await Promise.resolve();
  await nextTick();
};
const item = (name, type = "file") => ({ name, path: `/relay/${name}`, type, size: 1 });

function mount() {
  root = document.createElement("div");
  document.body.append(root);
  app = createApp(MergePartsTool);
  app.config.globalProperties.$t = (key, params) => (params ? `${key}:${Object.values(params).join(",")}` : key);
  app.mount(root);
  return root;
}

describe("MergePartsTool page", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resourcesApi.fetchFiles.mockReset();
  });
  afterEach(() => {
    app?.unmount();
    root?.remove();
  });

  it("scans the folder being browsed and groups the parts by file name", async () => {
    resourcesApi.fetchFiles.mockResolvedValue({
      items: [item("a.part0002"), item("a.part0001"), item("a.manifest.json"), item("logs", "directory"), item("b.part0003")],
    });
    mount();
    await vi.waitFor(() => expect(text()).toContain("mergeParts.groupCount:2"));
    // The folder the user was browsing when the entry was clicked is scanned first.
    expect(resourcesApi.fetchFiles).toHaveBeenCalledWith("vps", "/relay/");
    expect(root.querySelectorAll(".merge-group")).toHaveLength(2);
    // A gap-free group can be merged; one with missing parts cannot.
    const [a, b] = root.querySelectorAll(".merge-group");
    expect(a.querySelector("button").disabled).toBe(false);
    expect(b.querySelector("button").disabled).toBe(true);
    expect(b.textContent).toContain("mergeParts.groupMissing:0001, 0002");
    await click(a.querySelector("button"));
    expect(mutations.showPrompt).toHaveBeenCalledWith({
      name: "mergeParts",
      props: {
        items: [
          { path: "/relay/a.part0001", name: "a.part0001", source: "vps" },
          { path: "/relay/a.part0002", name: "a.part0002", source: "vps" },
        ],
      },
    });
  });

  it("says so when the folder has no parts and shows scan errors", async () => {
    resourcesApi.fetchFiles.mockResolvedValue({ items: [item("readme.txt")] });
    mount();
    await vi.waitFor(() => expect(text()).toContain("mergeParts.noParts"));
    resourcesApi.fetchFiles.mockRejectedValueOnce(new Error("folder not found"));
    root.querySelector("#merge-dir").value = "/other";
    root.querySelector("#merge-dir").dispatchEvent(new Event("input"));
    await nextTick();
    await click(button("mergeParts.scan"));
    await vi.waitFor(() => expect(text()).toContain("folder not found"));
    expect(resourcesApi.fetchFiles).toHaveBeenLastCalledWith("vps", "/other");
  });
});
