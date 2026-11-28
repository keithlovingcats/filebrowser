import { createApp, nextTick } from "vue";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const { relayApi, mutations, store } = vi.hoisted(() => {
  const mockStore = {
    state: {
      user: { permissions: { admin: true } },
      sources: { current: "alpha", info: { alpha: {}, beta: {} } },
    },
    getters: {},
  };
  mockStore.getters.isAdmin = () => mockStore.state.user.permissions.admin;
  return {
    relayApi: {
      status: vi.fn(),
      start: vi.fn(),
      next: vi.fn(),
      confirm: vi.fn(),
      retry: vi.fn(),
      changeURL: vi.fn(),
      cancel: vi.fn(),
    },
    mutations: { showPrompt: vi.fn(), closeTopPrompt: vi.fn() },
    store: mockStore,
  };
});

vi.mock("@/api/index.js", () => ({ relayApi }));
vi.mock("@/store/index.ts", () => ({ ...store, mutations }));
vi.mock("@/notify/index.ts", () => ({ notify: { showError: vi.fn(), showSuccess: vi.fn() } }));
vi.mock("@/utils/filesizes.js", () => ({ getHumanReadableFilesize: (n) => `${n}B` }));
const { goToItem, copyToClipboard } = vi.hoisted(() => ({ goToItem: vi.fn(), copyToClipboard: vi.fn() }));
vi.mock("@/utils/url.js", () => ({ goToItem }));
vi.mock("@/utils/clipboard.js", () => ({ copyToClipboard }));
vi.mock("@/components/ProgressBar.vue", () => ({ default: { props: ["val", "max", "valText"], template: "<div class='progress'>{{ valText }}</div>" } }));
vi.mock("@/views/Errors.vue", () => ({ default: { props: ["errorCode"], template: "<div class='errors'>{{ errorCode }}</div>" } }));

import RelayDownload from "./RelayDownload.vue";

let app;
let root;
const promptShown = () => mutations.showPrompt.mock.calls.at(-1)?.[0];

function taskState(overrides = {}) {
  return {
    state: "idle",
    current: 2,
    total: 3,
    chunk: 3,
    size: 9,
    name: "model.bin",
    originalName: "model.bin",
    dir: "/relay",
    source: "alpha",
    urlHost: "h.example.com",
    confirmed: [1],
    hashes: ["a", null, null],
    currentPart: { index: 2, fileName: "model.bin.part0002", size: 3, sha256: null },
    downloadedBytes: 0,
    speedBps: 0,
    retries: 0,
    error: null,
    freeBytes: 100,
    resumeCurrent: 0,
    validators: { hasEtag: true, hasLastModified: false },
    ...overrides,
  };
}

function mount() {
  root = document.createElement("div");
  document.body.append(root);
  app = createApp(RelayDownload);
  app.config.globalProperties.$t = (key, params) => (params ? `${key}:${Object.values(params).join(",")}` : key);
  // The real router echoes the given path plus the query; the href itself carries no extra prefix.
  app.mount(root);
  return root;
}

const text = () => root.textContent;
const button = (label) => [...root.querySelectorAll("button")].find((b) => b.textContent.trim().includes(label));
const click = async (el) => {
  el.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  await nextTick();
  await Promise.resolve();
  await nextTick();
};

describe("RelayDownload tool page", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    relayApi.status.mockResolvedValue({ state: "none", confirmed: [], hashes: [] });
    for (const fn of ["start", "next", "confirm", "retry", "changeURL", "cancel"]) {
      relayApi[fn].mockResolvedValue({});
    }
    store.state.user.permissions.admin = true;
  });
  afterEach(() => {
    app?.unmount();
    root?.remove();
    vi.useRealTimers();
  });

  it("shows a 403 and never calls the API for non-admins", async () => {
    store.state.user.permissions.admin = false;
    mount();
    await nextTick();
    expect(root.querySelector(".errors").textContent).toBe("403");
    expect(relayApi.status).not.toHaveBeenCalled();
  });

  it("renders the creation form with the current source preselected", async () => {
    mount();
    await vi.waitFor(() => expect(relayApi.status).toHaveBeenCalled());
    expect(root.querySelector("select").value).toBe("alpha");
    expect(root.querySelectorAll("select option")).toHaveLength(2);
    expect(text()).toContain("tools.relayDownload.name");
    expect(text()).toContain("relay.create");
    expect(text()).toContain("relay.preview");
  });

  it("validates the form before calling start", async () => {
    mount();
    await vi.waitFor(() => expect(root.querySelector("form")).toBeTruthy());
    await click(button("relay.create"));
    expect(text()).toContain("relay.validation.urlRequired");
    expect(relayApi.start).not.toHaveBeenCalled();

    await click(button("relay.advanced"));
    root.querySelector("#relay-url").value = "https://x.example.com/a.bin";
    root.querySelector("#relay-url").dispatchEvent(new Event("input"));
    root.querySelector("#relay-headers").value = "Authorization: Bearer t\nbad line";
    root.querySelector("#relay-headers").dispatchEvent(new Event("input"));
    await nextTick();
    await click(button("relay.create"));
    expect(text()).toContain("relay.validation.headersInvalid");
    expect(relayApi.start).not.toHaveBeenCalled();
  });

  it("previews with dryRun and shows the plan, creating nothing", async () => {
    relayApi.start.mockResolvedValueOnce({ state: "preview", name: "a.bin", size: 10, chunk: 5, total: 2, dir: "/relay", freeBytes: 50 });
    mount();
    await vi.waitFor(() => expect(root.querySelector("form")).toBeTruthy());
    await click(button("relay.advanced"));
    root.querySelector("#relay-url").value = "https://x.example.com/a.bin";
    root.querySelector("#relay-url").dispatchEvent(new Event("input"));
    root.querySelector("#relay-chunk").value = "5";
    root.querySelector("#relay-chunk").dispatchEvent(new Event("input"));
    root.querySelector("#relay-headers").value = "Authorization: Bearer t\nX-A: 1";
    root.querySelector("#relay-headers").dispatchEvent(new Event("input"));
    await nextTick();
    await click(button("relay.preview"));
    await vi.waitFor(() => expect(text()).toContain("relay.previewResult"));
    expect(relayApi.start).toHaveBeenCalledWith({
      url: "https://x.example.com/a.bin",
      source: "alpha",
      dir: "/relay",
      chunkSizeMB: 5,
      reserveMB: 1024,
      safetyFactor: 0.5,
      dryRun: true,
      headers: { Authorization: "Bearer t", "X-A": "1" },
    });
    expect(text()).toContain("relay.previewResult:10B,2,5B,50B");
  });

  it("creates the task without dryRun and then polls status every second", async () => {
    vi.useFakeTimers();
    relayApi.start.mockImplementationOnce(async () => {
      relayApi.status.mockResolvedValue(taskState());
    });
    mount();
    await vi.advanceTimersByTimeAsync(0);
    root.querySelector("#relay-url").value = "https://x.example.com/a.bin";
    root.querySelector("#relay-url").dispatchEvent(new Event("input"));
    await nextTick();
    await click(button("relay.create"));
    await vi.waitFor(() => expect(relayApi.start).toHaveBeenCalledTimes(1));
    expect(relayApi.start.mock.calls[0][0]).toMatchObject({ dryRun: false, chunkSizeMB: 0, safetyFactor: 0.5 });
    expect(relayApi.start.mock.calls[0][0]).not.toHaveProperty("headers");
    expect(relayApi.start.mock.calls[0][0]).not.toHaveProperty("name");
    // A task exists now: the next button is offered and polling runs.
    await vi.waitFor(() => expect(button("relay.next:2")).toBeTruthy());
    const callsAfterCreate = relayApi.status.mock.calls.length;
    await vi.advanceTimersByTimeAsync(2100);
    expect(relayApi.status.mock.calls.length).toBeGreaterThan(callsAfterCreate);
    // Only part 1 is confirmed; part 2 is current.
    expect(root.querySelector(".relay-part--done").textContent.trim()).toBe("1");
    expect(root.querySelector(".relay-part--current").textContent.trim()).toBe("2");
  });

  it("sends whole megabytes even when a fraction is typed", async () => {
    mount();
    await vi.waitFor(() => expect(root.querySelector("form")).toBeTruthy());
    root.querySelector("#relay-url").value = "https://x.example.com/a.bin";
    root.querySelector("#relay-url").dispatchEvent(new Event("input"));
    root.querySelector("#relay-chunk").value = "1.5";
    root.querySelector("#relay-chunk").dispatchEvent(new Event("input"));
    await nextTick();
    await click(button("relay.preview"));
    await vi.waitFor(() => expect(relayApi.start).toHaveBeenCalledTimes(1));
    // The backend decodes chunkSizeMB into an int; 1.5 would be refused as bad JSON.
    expect(relayApi.start.mock.calls[0][0]).toMatchObject({ chunkSizeMB: 2 });
  });

  it("copies the part hash through the shared clipboard helper", async () => {
    relayApi.status.mockResolvedValue(
      taskState({ state: "ready", currentPart: { index: 2, fileName: "model.bin.part0002", size: 3, sha256: "abc123" } })
    );
    mount();
    await vi.waitFor(() => expect(root.querySelector(".relay-copy")).toBeTruthy());
    await click(root.querySelector(".relay-copy"));
    // The helper has the execCommand fallback for insecure (http://) origins.
    expect(copyToClipboard).toHaveBeenCalledWith("abc123");
  });

  it("shows the computed default part size after a preview instead of leaving the field at 0", async () => {
    const previewResult = { state: "preview", name: "a.bin", size: 300 << 20, chunk: 128 << 20, total: 3, dir: "/relay", freeBytes: 50 << 30 };
    relayApi.start.mockResolvedValue(previewResult);
    mount();
    await vi.waitFor(() => expect(root.querySelector("form")).toBeTruthy());
    // Empty means "computed from the free space"; 0 is still what gets sent.
    expect(root.querySelector("#relay-chunk").value).toBe("");
    root.querySelector("#relay-url").value = "https://x.example.com/a.bin";
    root.querySelector("#relay-url").dispatchEvent(new Event("input"));
    await nextTick();
    await click(button("relay.preview"));
    await vi.waitFor(() => expect(text()).toContain("relay.previewResult"));
    expect(root.querySelector("#relay-chunk").value).toBe("128");
    // A value the user typed is never overwritten by a later preview.
    root.querySelector("#relay-chunk").value = "7";
    root.querySelector("#relay-chunk").dispatchEvent(new Event("input"));
    await nextTick();
    await click(button("relay.preview"));
    await vi.waitFor(() => expect(relayApi.start).toHaveBeenCalledTimes(2));
    expect(root.querySelector("#relay-chunk").value).toBe("7");
  });

  it("does not poll while there is no task", async () => {
    vi.useFakeTimers();
    mount();
    await vi.advanceTimersByTimeAsync(0);
    const calls = relayApi.status.mock.calls.length;
    await vi.advanceTimersByTimeAsync(5000);
    expect(relayApi.status.mock.calls.length).toBe(calls);
  });

  it("starts the next part from idle", async () => {
    relayApi.status.mockResolvedValue(taskState());
    mount();
    await vi.waitFor(() => expect(button("relay.next:2")).toBeTruthy());
    await click(button("relay.next:2"));
    expect(relayApi.next).toHaveBeenCalledTimes(1);
  });

  it("re-downloads only confirmed parts, and only while idle", async () => {
    relayApi.status.mockResolvedValue(taskState());
    mount();
    await vi.waitFor(() => expect(button("relay.redownload")).toBeTruthy());
    await click(button("relay.redownload"));
    const input = () => root.querySelector("#relay-redownload-index");
    expect(input()).toBeTruthy();
    // Part 2 is not confirmed: the button stays disabled.
    input().value = "2";
    input().dispatchEvent(new Event("input"));
    await nextTick();
    expect(button("relay.redownloadGo").disabled).toBe(true);
    input().value = "1";
    input().dispatchEvent(new Event("input"));
    await nextTick();
    expect(button("relay.redownloadGo").disabled).toBe(false);
    await click(button("relay.redownloadGo"));
    expect(relayApi.retry).toHaveBeenCalledWith(1);
  });

  it("asks for confirmation before deleting a ready part", async () => {
    relayApi.status.mockResolvedValue(taskState({ state: "ready", currentPart: { index: 2, fileName: "model.bin.part0002", size: 3, sha256: "abc" } }));
    mount();
    await vi.waitFor(() => expect(button("relay.confirm")).toBeTruthy());
    expect(text()).toContain("model.bin.part0002");
    expect(text()).toContain("abc");
    expect(text().includes("relay.noValidators")).toBe(false); // hasEtag is true
    // "Open folder" goes through goToItem with the source name and the task dir, in a new tab.
    const open = [...root.querySelectorAll("button")].find((b) => b.textContent.includes("relay.openFiles"));
    await click(open);
    expect(goToItem).toHaveBeenCalledWith("alpha", "/relay", null, true);
    const confirm = button("relay.confirm");
    await click(confirm);
    expect(relayApi.confirm).not.toHaveBeenCalled();
    expect(promptShown().name).toBe("generic");
    expect(promptShown().props.body).toContain("relay.confirmBody:model.bin.part0002,3B,abc");
    // Default checkbox: confirm and start the next part.
    await promptShown().props.buttons[1].action();
    expect(relayApi.confirm).toHaveBeenCalledWith(true);
    expect(mutations.closeTopPrompt).toHaveBeenCalled();
  });

  it("honours the checkbox when the user unchecks start-next", async () => {
    relayApi.status.mockResolvedValue(taskState({ state: "ready", currentPart: { index: 2, fileName: "model.bin.part0002", size: 3, sha256: "abc" } }));
    mount();
    await vi.waitFor(() => expect(button("relay.confirm")).toBeTruthy());
    const checkbox = root.querySelector(".relay-check input[type=checkbox]");
    checkbox.checked = false;
    checkbox.dispatchEvent(new Event("change"));
    await nextTick();
    await click(button("relay.confirm"));
    await promptShown().props.buttons[1].action();
    expect(relayApi.confirm).toHaveBeenCalledWith(false);
  });

  it("shows the error, retries, and swaps the link inline", async () => {
    relayApi.status.mockResolvedValue(taskState({ state: "error", error: "upstream 403", retries: 3 }));
    mount();
    await vi.waitFor(() => expect(button("relay.retry")).toBeTruthy());
    expect(text()).toContain("upstream 403");
    expect(text()).toContain("relay.task.retries");
    await click(button("relay.retry"));
    expect(relayApi.retry).toHaveBeenCalledWith(0);

    await click(button("relay.changeUrl"));
    const input = () => root.querySelector("#relay-new-url");
    expect(input()).toBeTruthy();
    expect(button("relay.changeUrlGo").disabled).toBe(true);
    input().value = "https://x.example.com/fresh";
    input().dispatchEvent(new Event("input"));
    await nextTick();
    expect(button("relay.changeUrlGo").disabled).toBe(false);
    await click(button("relay.changeUrlGo"));
    expect(relayApi.changeURL).toHaveBeenCalledWith("https://x.example.com/fresh");
  });

  it("warns when the upstream gives no validators", async () => {
    relayApi.status.mockResolvedValue(taskState({ validators: { hasEtag: false, hasLastModified: false } }));
    mount();
    await vi.waitFor(() => expect(text()).toContain("relay.noValidators"));
  });

  it("renders progress while downloading", async () => {
    relayApi.status.mockResolvedValue(taskState({ state: "downloading", downloadedBytes: 1, speedBps: 7 }));
    mount();
    await vi.waitFor(() => expect(root.querySelector(".progress")).toBeTruthy());
    expect(root.querySelector(".progress").textContent).toContain("relay.progress:1B,3B,33");
    expect(text()).toContain("relay.speed:7B");
    expect(button("relay.next:2")).toBeUndefined();
  });

  it("asks before cancelling, and clears a finished task without asking", async () => {
    relayApi.status.mockResolvedValue(taskState());
    mount();
    await vi.waitFor(() => expect(button("relay.cancel")).toBeTruthy());
    await click(button("relay.cancel"));
    expect(relayApi.cancel).not.toHaveBeenCalled();
    expect(promptShown().props.title).toBe("relay.cancelTitle");
    await promptShown().props.buttons[1].action();
    expect(relayApi.cancel).toHaveBeenCalledTimes(1);

    app.unmount();
    relayApi.status.mockResolvedValue(taskState({ state: "finished", confirmed: [1, 2, 3] }));
    mount();
    await vi.waitFor(() => expect(button("relay.clear")).toBeTruthy());
    expect(text()).toContain("relay.finished:model.bin.manifest.json");
    expect(button("relay.cancel")).toBeUndefined();
    await click(button("relay.clear"));
    expect(relayApi.cancel).toHaveBeenCalledTimes(2);
    expect(promptShown().props.title).toBe("relay.cancelTitle"); // unchanged: no new prompt
  });

  it("surfaces API failures through the notifier without breaking the page", async () => {
    const { notify } = await import("@/notify/index.ts");
    relayApi.next.mockRejectedValueOnce(new Error("disk full"));
    relayApi.status.mockResolvedValue(taskState());
    mount();
    await vi.waitFor(() => expect(button("relay.next:2")).toBeTruthy());
    await click(button("relay.next:2"));
    await vi.waitFor(() => expect(notify.showError).toHaveBeenCalledWith("disk full"));
  });
});
