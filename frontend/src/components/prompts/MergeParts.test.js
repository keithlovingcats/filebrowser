import { createApp, nextTick } from "vue";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const { relayApi, mutations } = vi.hoisted(() => ({
  relayApi: { merge: vi.fn(), mergeStatus: vi.fn() },
  mutations: { showPrompt: vi.fn(), closeTopPrompt: vi.fn(), setReload: vi.fn() },
}));

vi.mock("@/api/index.js", () => ({ relayApi }));
const { listing } = vi.hoisted(() => ({ listing: { req: { items: [] } } }));
vi.mock("@/store/index.ts", () => ({ mutations, state: listing }));
vi.mock("@/notify/index.ts", () => ({ notify: { showError: vi.fn(), showSuccess: vi.fn() } }));
vi.mock("@/utils/filesizes.js", () => ({ getHumanReadableFilesize: (n) => `${n}B` }));
vi.mock("@/components/ProgressBar.vue", () => ({ default: { props: ["val", "max", "valText"], template: "<div class='progress'>{{ valText }}</div>" } }));

import MergeParts from "./MergeParts.vue";

let app;
let root;
const running = { id: "job1", state: "running", outputName: "model.bin", error: "", processedBytes: 0, totalBytes: 30, verifiedParts: 0, totalParts: 3 };
const items = (names, dir = "/parts", source = "src") => names.map((name) => ({ path: `${dir}/${name}`, name, source }));

function mount(list) {
  root = document.createElement("div");
  document.body.append(root);
  app = createApp(MergeParts, { items: list });
  app.config.globalProperties.$t = (key, params) => (params ? `${key}:${Object.values(params).join(",")}` : key);
  app.mount(root);
  return root;
}
const text = () => root.textContent;
const button = (label) => [...root.querySelectorAll("button")].find((b) => b.textContent.trim() === label);
const click = async (el) => {
  el.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  await nextTick();
  await Promise.resolve();
  await Promise.resolve();
  await nextTick();
};

describe("MergeParts prompt", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    listing.req.items = [];
    relayApi.merge.mockReset();
    relayApi.mergeStatus.mockReset();
  });
  afterEach(() => {
    app?.unmount();
    root?.remove();
    vi.useRealTimers();
  });

  it("lists missing part numbers and refuses to start", async () => {
    mount(items(["model.bin.part0001", "model.bin.part0003"]));
    await nextTick();
    expect(text()).toContain("mergeParts.partsCount:2");
    expect(text()).toContain("mergeParts.missingHelp:0002");
    expect(button("mergeParts.start").disabled).toBe(true);
  });

  it("counts parts present in the folder but not selected as missing", async () => {
    listing.req.items = [
      { name: "demo.bin.part0001" },
      { name: "demo.bin.part0002" },
      { name: "demo.bin.part0003" },
      { name: "demo.bin.manifest.json" },
      { name: "other.part0009" },
    ];
    mount(items(["demo.bin.part0001"]));
    await nextTick();
    expect(text()).toContain("mergeParts.missingHelp:0002, 0003");
    expect(button("mergeParts.start").disabled).toBe(true);
  });

  it("refuses parts spread over different folders", async () => {
    mount([...items(["model.bin.part0001"]), ...items(["model.bin.part0002"], "/other")]);
    await nextTick();
    expect(text()).toContain("mergeParts.sameFolder");
    expect(button("mergeParts.start").disabled).toBe(true);
  });

  it("sends the sorted parts, polls progress, and reloads the listing on success", async () => {
    vi.useFakeTimers();
    relayApi.merge.mockResolvedValueOnce(running);
    relayApi.mergeStatus.mockResolvedValueOnce({ ...running, processedBytes: 10, verifiedParts: 1 });
    relayApi.mergeStatus.mockResolvedValueOnce({ ...running, state: "done", processedBytes: 30, verifiedParts: 3 });
    mount(items(["model.bin.part0002", "model.bin.part0001", "model.bin.part0003"]));
    await nextTick();
    expect(root.querySelector("#merge-output-name").value).toBe("model.bin");
    root.querySelector("#merge-output-name").value = "renamed.bin";
    root.querySelector("#merge-output-name").dispatchEvent(new Event("input"));
    await nextTick();
    await click(button("mergeParts.start"));
    expect(relayApi.merge).toHaveBeenCalledWith({
      source: "src",
      dir: "/parts",
      parts: ["model.bin.part0001", "model.bin.part0002", "model.bin.part0003"],
      outputName: "renamed.bin",
      deleteParts: false,
      deleteWhileMerging: false,
    });
    expect(text()).toContain("mergeParts.verified:0,3");
    await vi.advanceTimersByTimeAsync(600);
    expect(text()).toContain("mergeParts.verified:1,3");
    await vi.advanceTimersByTimeAsync(500);
    expect(text()).toContain("mergeParts.done:model.bin,30B");
    expect(mutations.setReload).toHaveBeenCalledWith(true);
    expect(relayApi.mergeStatus).toHaveBeenLastCalledWith("job1");
  });

  it("asks before merging without a manifest and then resends with the skip flag", async () => {
    relayApi.merge.mockRejectedValueOnce(Object.assign(new Error("no manifest"), { status: 428 }));
    relayApi.merge.mockResolvedValueOnce(running);
    relayApi.mergeStatus.mockResolvedValue({ ...running, state: "done", processedBytes: 30, verifiedParts: 3 });
    mount(items(["model.bin.part0001"]));
    await nextTick();
    await click(button("mergeParts.start"));
    await vi.waitFor(() => expect(mutations.showPrompt).toHaveBeenCalled());
    const prompt = mutations.showPrompt.mock.calls.at(-1)[0];
    expect(prompt.name).toBe("generic");
    expect(prompt.props.title).toBe("mergeParts.noManifestTitle");
    expect(relayApi.merge).toHaveBeenCalledTimes(1);
    await prompt.props.buttons[1].action();
    await vi.waitFor(() => expect(relayApi.merge).toHaveBeenCalledTimes(2));
    expect(relayApi.merge.mock.calls[1][0]).toMatchObject({ skipManifestCheck: true });
    expect(relayApi.merge.mock.calls[1][0].parts).toEqual(["model.bin.part0001"]);
  });

  it("cancelling the manifest prompt submits nothing further", async () => {
    relayApi.merge.mockRejectedValueOnce(Object.assign(new Error("no manifest"), { status: 428 }));
    mount(items(["model.bin.part0001"]));
    await nextTick();
    await click(button("mergeParts.start"));
    await vi.waitFor(() => expect(mutations.showPrompt).toHaveBeenCalled());
    await mutations.showPrompt.mock.calls.at(-1)[0].props.buttons[0].action();
    await nextTick();
    expect(relayApi.merge).toHaveBeenCalledTimes(1);
  });

  it("Esc or the X button on the manifest prompt unblocks the form", async () => {
    relayApi.merge.mockRejectedValueOnce(Object.assign(new Error("no manifest"), { status: 428 }));
    mount(items(["model.bin.part0001"]));
    await nextTick();
    await click(button("mergeParts.start"));
    await vi.waitFor(() => expect(mutations.showPrompt).toHaveBeenCalled());
    const prompt = mutations.showPrompt.mock.calls.at(-1)[0];
    // Esc / the X button close the prompt without clicking a button; the store
    // only runs the prompt's `cancel` hook, so that is what has to settle it.
    expect(typeof prompt.cancel).toBe("function");
    await prompt.cancel();
    await nextTick();
    expect(relayApi.merge).toHaveBeenCalledTimes(1);
    // start() must have reached its finally: busy is off, the form is usable again.
    expect(button("mergeParts.start").disabled).toBe(false);
  });

  it("shows a hash mismatch reported by the server", async () => {
    relayApi.merge.mockResolvedValueOnce(running);
    relayApi.mergeStatus.mockResolvedValue({ ...running, state: "error", verifiedParts: 1, error: "第 2 片 SHA256 不一致" });
    mount(items(["model.bin.part0001", "model.bin.part0002"]));
    await nextTick();
    await click(button("mergeParts.start"));
    await vi.waitFor(() => expect(text()).toContain("mergeParts.failed:第 2 片 SHA256 不一致"));
    expect(mutations.setReload).not.toHaveBeenCalled();
  });

  it("keeps the two delete options mutually exclusive", async () => {
    mount(items(["model.bin.part0001"]));
    await nextTick();
    const [deleteParts, deleteWhileMerging] = root.querySelectorAll(".merge-check input[type=checkbox]");
    deleteParts.checked = true;
    deleteParts.dispatchEvent(new Event("change"));
    await nextTick();
    expect(deleteWhileMerging.disabled).toBe(true);
    deleteParts.checked = false;
    deleteParts.dispatchEvent(new Event("change"));
    await nextTick();
    deleteWhileMerging.checked = true;
    deleteWhileMerging.dispatchEvent(new Event("change"));
    await nextTick();
    expect(deleteParts.disabled).toBe(true);
    relayApi.merge.mockResolvedValueOnce(running);
    relayApi.mergeStatus.mockResolvedValue({ ...running, state: "done" });
    await click(button("mergeParts.start"));
    expect(relayApi.merge.mock.calls[0][0]).toMatchObject({ deleteWhileMerging: true, deleteParts: false });
  });

  it("drops a stale poll that lands after the final one", async () => {
    vi.useFakeTimers();
    relayApi.merge.mockResolvedValueOnce(running);
    let resolveStale;
    // Poll A is sent first but answered last; poll B reports the finished merge.
    relayApi.mergeStatus.mockImplementationOnce(() => new Promise((resolve) => { resolveStale = resolve; }));
    relayApi.mergeStatus.mockResolvedValueOnce({ ...running, state: "done", processedBytes: 30, verifiedParts: 3 });
    mount(items(["model.bin.part0001"]));
    await nextTick();
    await click(button("mergeParts.start"));
    await vi.advanceTimersByTimeAsync(600); // A sent
    await vi.advanceTimersByTimeAsync(500); // B sent and answered: done
    await vi.waitFor(() => expect(text()).toContain("mergeParts.done:model.bin,30B"));
    resolveStale({ ...running, processedBytes: 10 });
    await nextTick();
    await nextTick();
    expect(text()).toContain("mergeParts.done:model.bin,30B");
    expect(text()).not.toContain("mergeParts.failed");
  });

  it("never polls from a prompt dismissed while the merge request was in flight", async () => {
    vi.useFakeTimers();
    let resolveMerge;
    relayApi.merge.mockImplementationOnce(() => new Promise((resolve) => { resolveMerge = resolve; }));
    mount(items(["model.bin.part0001"]));
    await nextTick();
    await click(button("mergeParts.start"));
    // Cancel is disabled while busy; Esc / the X button unmount the prompt instead.
    expect(button("general.cancel").disabled).toBe(true);
    app.unmount();
    root.remove();
    app = null;
    root = null;
    resolveMerge(running);
    await nextTick();
    await Promise.resolve();
    await nextTick();
    await vi.advanceTimersByTimeAsync(2000);
    expect(relayApi.mergeStatus).not.toHaveBeenCalled();
  });

  it("shows the server's message, not the raw JSON body, when a poll fails", async () => {
    vi.useFakeTimers();
    relayApi.merge.mockResolvedValueOnce(running);
    relayApi.mergeStatus.mockRejectedValueOnce(new Error('{"status":404,"message":"合并任务不存在"}'));
    mount(items(["model.bin.part0001"]));
    await nextTick();
    await click(button("mergeParts.start"));
    await vi.advanceTimersByTimeAsync(600);
    expect(text()).toContain("mergeParts.failed:合并任务不存在");
    expect(text()).not.toContain('{"status"');
  });

  it("closing a running merge stops polling and still reloads the listing", async () => {
    vi.useFakeTimers();
    relayApi.merge.mockResolvedValueOnce(running);
    relayApi.mergeStatus.mockResolvedValue(running);
    mount(items(["model.bin.part0001"]));
    await nextTick();
    await click(button("mergeParts.start"));
    await vi.advanceTimersByTimeAsync(600);
    const calls = relayApi.mergeStatus.mock.calls.length;
    await click(button("general.close"));
    await vi.advanceTimersByTimeAsync(2000);
    expect(relayApi.mergeStatus.mock.calls.length).toBe(calls);
    expect(mutations.setReload).toHaveBeenCalledWith(true);
    expect(mutations.closeTopPrompt).toHaveBeenCalled();
  });
});
