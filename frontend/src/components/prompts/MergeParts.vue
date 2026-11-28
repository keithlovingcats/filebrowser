<template>
  <div class="card-content merge-parts">
    <p>{{ $t("mergeParts.description") }}</p>

    <template v-if="phase === 'form'">
      <p class="merge-summary">{{ $t("mergeParts.partsCount", { count: parts.length }) }}</p>
      <p class="merge-base">
        <i class="material-symbols">insert_drive_file</i>
        <span>{{ base }}</span>
      </p>
      <p v-if="!sameFolder" class="merge-error" role="alert">{{ $t("mergeParts.sameFolder") }}</p>
      <p v-else-if="missing.length > 0" class="merge-error" role="alert">
        {{ $t("mergeParts.missingHelp", { list: missing.join(", ") }) }}
      </p>
      <label class="merge-label" for="merge-output-name">{{ $t("mergeParts.outputName") }}</label>
      <input id="merge-output-name" v-model.trim="outputName" class="input" type="text" />
      <label class="merge-check">
        <input v-model="deleteParts" type="checkbox" :disabled="deleteWhileMerging" />
        {{ $t("mergeParts.deleteParts") }}
      </label>
      <label class="merge-check">
        <input v-model="deleteWhileMerging" type="checkbox" :disabled="deleteParts" />
        {{ $t("mergeParts.deleteWhileMerging") }}
      </label>
    </template>

    <template v-else-if="phase === 'running'">
      <ProgressBar :val="status.processedBytes" :max="status.totalBytes" :val-text="progressText" size="big" />
      <p class="merge-summary">
        {{ $t("mergeParts.verified", { verified: status.verifiedParts, total: status.totalParts }) }}
      </p>
    </template>

    <template v-else>
      <p v-if="status.state === 'done'" class="merge-ok" role="status">
        <i class="material-symbols">check_circle</i>
        {{ $t("mergeParts.done", { name: status.outputName, size: human(status.totalBytes) }) }}
      </p>
      <p v-else class="merge-error" role="alert">
        {{ $t("mergeParts.failed", { error: status.error || "" }) }}
      </p>
    </template>
  </div>

  <div class="card-actions">
    <button v-if="phase === 'form'" type="button" class="button button--flat button--grey" :disabled="busy" @click="close">
      {{ $t("general.cancel") }}
    </button>
    <button v-else type="button" class="button button--flat button--grey" @click="close">
      {{ $t("general.close") }}
    </button>
    <button v-if="phase === 'form'" type="button" class="button" :disabled="!canStart || busy" @click="start">
      {{ $t("mergeParts.start") }}
    </button>
  </div>
</template>

<script>
import { mutations, state } from "@/store/index.ts";
import { relayApi } from "@/api/index.js";
import { notify } from "@/notify/index.ts";
import ProgressBar from "@/components/ProgressBar.vue";
import { getHumanReadableFilesize } from "@/utils/filesizes.js";

const PART_SUFFIX = /\.part(\d{4})$/i;
const POLL_MS = 500;

// The message of a failed API call for display. fetchURL throws an HttpError
// whose message is the raw response body, i.e. the backend's {"status","message"}
// envelope; unwrap it. Anything else (network error, plain text) is returned as is.
function errorText(err) {
  const raw = err instanceof Error ? err.message : String(err ?? "");
  try {
    const body = JSON.parse(raw);
    if (body && typeof body === "object" && typeof body.message === "string") {
      return body.message;
    }
  } catch {
    // Not an API envelope.
  }
  return raw;
}

// Splits "dir/name.part0007" into { dir, name, index, base }.
function describePart(path, name, source) {
  const full = path || name || "";
  const fileName = name || full.slice(full.lastIndexOf("/") + 1);
  const dir = full.slice(0, Math.max(0, full.lastIndexOf("/"))) || "/";
  const match = PART_SUFFIX.exec(fileName);
  return {
    dir,
    fileName,
    source,
    index: match ? Number.parseInt(match[1], 10) : 0,
    base: match ? fileName.slice(0, match.index) : "",
  };
}

export default {
  name: "mergeParts",
  components: { ProgressBar },
  props: {
    items: { type: Array, default: () => [] },
  },
  data() {
    return {
      phase: "form",
      busy: false,
      // Set once the prompt is dismissed: the merge request or a poll may still
      // be in flight, and their continuations must not touch a dead prompt.
      closed: false,
      // Sequence number of the latest status request; responses to older ones
      // are dropped (a slow "running" landing after "done" used to turn the
      // success panel into "failed").
      pollSeq: 0,
      deleteParts: false,
      deleteWhileMerging: false,
      outputName: "",
      status: {
        id: "",
        state: "",
        outputName: "",
        error: "",
        processedBytes: 0,
        totalBytes: 0,
        verifiedParts: 0,
        totalParts: 0,
      },
      pollTimer: null,
    };
  },
  computed: {
    parts() {
      return this.items.map((item) => describePart(item.path, item.name, item.source)).sort((a, b) => a.index - b.index);
    },
    base() {
      return this.parts[0]?.base || "";
    },
    sameFolder() {
      return this.parts.length > 0 && this.parts.every((p) => p.dir === this.parts[0]?.dir);
    },
    // Numbers missing between 0001 and the highest part number known for
    // this base name (FR-21). Besides the selection, the current folder
    // listing is consulted, so forgetting to select part0003 is caught too.
    missing() {
      const have = new Set(this.parts.map((p) => p.index));
      const known = new Set(have);
      for (const item of state.req?.items || []) {
        const name = item?.name || "";
        const match = PART_SUFFIX.exec(name);
        if (match && name.slice(0, match.index) === this.base) {
          known.add(Number.parseInt(match[1], 10));
        }
      }
      const gaps = [];
      for (let i = 1; i <= Math.max(0, ...known); i++) {
        if (!have.has(i)) {
          gaps.push(String(i).padStart(4, "0"));
        }
      }
      return gaps;
    },
    canStart() {
      return (
        this.parts.length > 0 &&
        this.sameFolder &&
        this.missing.length === 0 &&
        this.base !== "" &&
        this.parts.every((p) => p.index > 0)
      );
    },
    progressText() {
      const percent = this.status.totalBytes ? Math.min(100, Math.floor((this.status.processedBytes / this.status.totalBytes) * 100)) : 0;
      return this.$t("mergeParts.progress", {
        done: this.human(this.status.processedBytes),
        total: this.human(this.status.totalBytes),
        percent,
      });
    },
  },
  watch: {
    base: {
      immediate: true,
      handler(base) {
        this.outputName = base;
      },
    },
  },
  beforeUnmount() {
    this.closed = true;
    this.stopPolling();
  },
  methods: {
    human(bytes) {
      return getHumanReadableFilesize(Number(bytes) || 0);
    },
    close() {
      this.closed = true;
      // Closing only stops the progress display; a running merge continues on
      // the server and its output appears on the next listing refresh.
      this.stopPolling();
      if (this.phase !== "form") {
        mutations.setReload(true);
      }
      mutations.closeTopPrompt();
    },
    async start() {
      if (!this.canStart) {
        return;
      }
      const first = this.parts[0];
      const request = {
        source: first.source,
        dir: first.dir,
        parts: this.parts.map((p) => p.fileName),
        outputName: this.outputName || first.base,
        deleteParts: this.deleteParts,
        deleteWhileMerging: this.deleteWhileMerging,
      };
      this.busy = true;
      try {
        await this.submit(request);
      } catch (error) {
        // No manifest: ask once, then retry with verification skipped (FR-22).
        if (error?.status === 428) {
          if (this.closed) {
            // Dismissed while the request was in flight: no prompt to ask in.
            return;
          }
          const confirmed = await this.confirmWithoutManifest();
          if (confirmed) {
            try {
              await this.submit({ ...request, skipManifestCheck: true });
            } catch (retryError) {
              notify.showError(retryError?.message || String(retryError));
            }
          }
        } else {
          notify.showError(error?.message || String(error));
        }
      } finally {
        this.busy = false;
      }
    },
    async submit(request) {
      const status = await relayApi.merge(request);
      if (this.closed) {
        // Dismissed while the request was in flight: the merge (if it started)
        // runs on the server and its output shows on the next listing refresh;
        // never poll or repaint a prompt that no longer exists.
        return;
      }
      this.status = status;
      this.phase = "running";
      this.startPolling();
    },
    confirmWithoutManifest() {
      return new Promise((resolve) => {
        const answer = (value) => {
          // Resolve before closing: closeTopPrompt runs this prompt's `cancel`
          // hook, and settling it afterwards would turn "yes" into "no".
          resolve(value);
          mutations.closeTopPrompt();
        };
        mutations.showPrompt({
          name: "generic",
          // Esc and the X button close the prompt without clicking a button, and
          // the store only calls `cancel` on close - so resolve(false) here too,
          // or the await in start() hangs and `busy` stays true forever.
          cancel: () => resolve(false),
          props: {
            title: this.$t("mergeParts.noManifestTitle"),
            body: this.$t("mergeParts.noManifest"),
            buttons: [
              {
                label: this.$t("general.cancel"),
                className: "button--grey",
                action: () => answer(false),
              },
              {
                label: this.$t("mergeParts.start"),
                className: "button--red",
                action: () => answer(true),
              },
            ],
          },
        });
      });
    },
    startPolling() {
      this.stopPolling();
      this.pollTimer = setInterval(() => this.refresh(), POLL_MS);
    },
    stopPolling() {
      // Also invalidates whichever request is still in flight (see refresh()).
      this.pollSeq += 1;
      if (this.pollTimer) {
        clearInterval(this.pollTimer);
        this.pollTimer = null;
      }
    },
    async refresh() {
      // Only the newest request may write the status: setInterval does not wait
      // for the previous poll, and a slow "running" answer landing after "done"
      // used to turn the success panel into "failed".
      const seq = ++this.pollSeq;
      let status;
      try {
        status = await relayApi.mergeStatus(this.status.id);
      } catch (error) {
        if (seq !== this.pollSeq) {
          return;
        }
        this.stopPolling();
        this.status = { ...this.status, state: "error", error: errorText(error) };
        this.phase = "done";
        return;
      }
      if (seq !== this.pollSeq) {
        return;
      }
      this.status = status;
      if (status.state !== "running") {
        this.stopPolling();
        this.phase = "done";
        if (status.state === "done") {
          mutations.setReload(true);
        }
      }
    },
  },
};
</script>

<style scoped>
.merge-parts {
  display: flex;
  flex-direction: column;
  gap: 0.6em;
  min-width: 22rem;
  max-width: 32rem;
}

.merge-summary {
  margin: 0;
  color: var(--textSecondary);
}

.merge-base {
  display: flex;
  align-items: center;
  gap: 0.4em;
  margin: 0;
  word-break: break-all;
}

.merge-label {
  font-size: 0.85em;
  color: var(--textSecondary);
}

.merge-check {
  display: flex;
  align-items: center;
  gap: 0.5em;
}

.merge-error,
.merge-ok {
  display: flex;
  align-items: center;
  gap: 0.4em;
  margin: 0;
}

.merge-error {
  color: var(--red, #d32f2f);
}

.merge-ok {
  color: var(--green, #2e7d32);
}
</style>
