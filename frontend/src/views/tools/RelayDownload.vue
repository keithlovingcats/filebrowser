<template>
  <div class="relay-download">
    <div v-if="!isAdmin" class="card padding-normal">
      <errors :errorCode="403" />
    </div>

    <!-- No task yet: creation form with an optional preview -->
    <div v-else-if="status.state === 'none'" class="card padding-normal">
      <div class="card-title">
        <h1>{{ $t('tools.relayDownload.name') }}</h1>
        <p class="description">{{ $t('relay.intro') }}</p>
      </div>
      <form class="relay-form" novalidate @submit.prevent="onSubmit">
        <div class="relay-field">
          <label class="relay-label" for="relay-url">{{ $t('relay.url') }}</label>
          <input
            id="relay-url"
            v-model.trim="form.url"
            class="input"
            type="url"
            required
            :placeholder="$t('relay.urlPlaceholder')"
            :disabled="busy"
          />
        </div>

        <div class="relay-row">
          <div class="relay-field">
            <label class="relay-label" for="relay-source">{{ $t('general.source') }}</label>
            <select id="relay-source" v-model="form.source" class="input" required :disabled="busy">
              <option v-for="name in sourceNames" :key="name" :value="name">{{ name }}</option>
            </select>
          </div>
          <div class="relay-field">
            <label class="relay-label" for="relay-dir">{{ $t('relay.dir') }}</label>
            <input
              id="relay-dir"
              v-model.trim="form.dir"
              class="input"
              required
              :placeholder="$t('relay.dirPlaceholder')"
              :disabled="busy"
            />
          </div>
        </div>
        <p class="relay-help">{{ $t('relay.dirHelp', { dir: form.dir || '/' }) }}</p>

        <div class="relay-row">
          <div class="relay-field">
            <label class="relay-label" for="relay-name">{{ $t('relay.name') }}</label>
            <input
              id="relay-name"
              v-model.trim="form.name"
              class="input"
              :placeholder="$t('relay.namePlaceholder')"
              :disabled="busy"
            />
          </div>
          <div class="relay-field">
            <label class="relay-label" for="relay-chunk">{{ $t('relay.chunkSize') }}</label>
            <input
              id="relay-chunk"
              v-model.number="form.chunkSizeMB"
              class="input"
              type="number"
              min="0"
              step="1"
              :placeholder="$t('relay.chunkPlaceholder')"
              :disabled="busy"
            />
            <p class="relay-help">{{ $t('relay.chunkAuto') }}</p>
          </div>
        </div>

        <button
          type="button"
          class="button button--flat relay-advanced-toggle"
          :class="{ 'relay-advanced-toggle--open': showAdvanced }"
          :aria-expanded="showAdvanced ? 'true' : 'false'"
          @click="showAdvanced = !showAdvanced"
        >
          <i class="material-symbols">expand_more</i>
          {{ $t('relay.advanced') }}
        </button>

        <div v-if="showAdvanced" class="relay-row">
          <div class="relay-field">
            <label class="relay-label" for="relay-reserve">{{ $t('relay.reserve') }}</label>
            <input
              id="relay-reserve"
              v-model.number="form.reserveMB"
              class="input"
              type="number"
              min="0"
              step="1"
              :disabled="busy"
            />
          </div>
          <div class="relay-field">
            <label class="relay-label" for="relay-factor">{{ $t('relay.safetyFactor') }}</label>
            <input
              id="relay-factor"
              v-model.number="form.safetyFactor"
              class="input"
              type="number"
              min="1"
              max="100"
              step="1"
              :disabled="busy"
            />
            <p class="relay-help">{{ $t('relay.safetyFactorHelp') }}</p>
          </div>
          <div class="relay-field relay-field--wide">
            <label class="relay-label" for="relay-headers">{{ $t('relay.headers') }}</label>
            <textarea
              id="relay-headers"
              v-model.trim="form.headers"
              class="input relay-headers"
              rows="2"
              :placeholder="$t('relay.headersPlaceholder')"
              :disabled="busy"
            ></textarea>
            <p class="relay-help">{{ $t('relay.headersHelp') }}</p>
          </div>
        </div>

        <p v-if="formError" class="relay-error" role="alert">{{ formError }}</p>

        <div v-if="preview" class="relay-preview">
          <i class="material-symbols">info</i>
          <span>{{
            $t('relay.previewResult', {
              size: human(preview.size),
              total: preview.total,
              chunk: human(preview.chunk),
              free: human(preview.freeBytes),
            })
          }}</span>
        </div>

        <div class="relay-actions">
          <button type="button" class="button button--flat" :disabled="busy" @click="onPreview">
            {{ $t('relay.preview') }}
          </button>
          <button type="submit" class="button" :disabled="busy">
            {{ $t('relay.create') }}
          </button>
        </div>
      </form>
    </div>

    <!-- A task exists: status, progress and state-specific actions -->
    <div v-else class="card padding-normal">
      <div class="card-title">
        <h1>{{ $t('tools.relayDownload.name') }}</h1>
        <p class="description">{{ $t('relay.task.title') }}</p>
      </div>

      <dl class="relay-info">
        <dt>{{ $t('relay.task.fileName') }}</dt>
        <dd>{{ status.name }}</dd>
        <dt>{{ $t('relay.task.totalSize') }}</dt>
        <dd>{{ human(status.size) }}</dd>
        <dt>{{ $t('relay.task.partSize') }}</dt>
        <dd>{{ human(status.chunk) }}</dd>
        <dt>{{ $t('relay.task.part') }}</dt>
        <dd>{{ $t('relay.task.partOf', { current: status.current, total: status.total }) }}</dd>
        <dt>{{ $t('relay.task.state') }}</dt>
        <dd><span class="relay-state" :class="`relay-state--${status.state}`">{{ stateLabel }}</span></dd>
        <template v-if="status.retries > 0">
          <dt>{{ $t('relay.task.retries') }}</dt>
          <dd>{{ status.retries }}</dd>
        </template>
        <dt>{{ $t('relay.task.free') }}</dt>
        <dd>{{ human(status.freeBytes) }}</dd>
        <dt>{{ $t('relay.task.host') }}</dt>
        <dd>{{ status.urlHost }}</dd>
      </dl>

      <p v-if="!status.validators?.hasEtag && !status.validators?.hasLastModified" class="relay-warn">
        <i class="material-symbols">warning</i>
        {{ $t('relay.noValidators') }}
      </p>

      <div v-if="status.state === 'downloading' && status.currentPart" class="relay-progress">
        <ProgressBar :val="status.downloadedBytes" :max="status.currentPart.size" :val-text="progressText" size="big" />
        <p class="relay-speed">{{ $t('relay.speed', { speed: human(status.speedBps) }) }}</p>
      </div>

      <div v-if="status.state === 'ready' && status.currentPart" class="relay-ready">
        <p>{{ $t('relay.readyHint') }}</p>
        <div class="relay-part-file">
          <i class="material-symbols">insert_drive_file</i>
          <span>{{ status.currentPart.fileName }}</span>
          <span class="relay-part-size">{{ human(status.currentPart.size) }}</span>
        </div>
        <div v-if="status.currentPart.sha256" class="relay-hash">
          <span class="relay-hash-label">{{ $t('relay.sha256') }}</span>
          <code>{{ status.currentPart.sha256 }}</code>
          <button type="button" class="relay-copy" :title="$t('relay.copy')" :aria-label="$t('relay.copy')" @click="copyHash">
            <i class="material-symbols">content_copy</i>
          </button>
        </div>
        <button type="button" class="button button--flat" @click="openFiles">
          <i class="material-symbols">folder_open</i>
          {{ $t('relay.openFiles') }}
        </button>
        <label class="relay-check">
          <input v-model="startNext" type="checkbox" />
          {{ $t('relay.confirmNext') }}
        </label>
        <button type="button" class="button button--red" :disabled="busy" @click="confirmPart">
          {{ $t('relay.confirm') }}
        </button>
      </div>

      <div v-if="status.state === 'error'" class="relay-error-box">
        <p class="relay-error" role="alert">{{ status.error }}</p>
        <div class="relay-actions">
          <button type="button" class="button" :disabled="busy" @click="retryCurrent">
            <i class="material-symbols">replay</i>
            {{ $t('relay.retry') }}
          </button>
          <button type="button" class="button button--flat" :disabled="busy" @click="showChangeUrl = !showChangeUrl">
            {{ $t('relay.changeUrl') }}
          </button>
        </div>
        <div v-if="showChangeUrl" class="relay-inline-form">
          <label class="relay-label" for="relay-new-url">{{ $t('relay.newUrl') }}</label>
          <input
            id="relay-new-url"
            v-model.trim="newUrl"
            class="input"
            type="url"
            :placeholder="$t('relay.newUrlPlaceholder')"
            :disabled="busy"
          />
          <button type="button" class="button" :disabled="busy || !newUrl" @click="applyNewUrl">
            {{ $t('relay.changeUrlGo') }}
          </button>
        </div>
      </div>

      <div v-if="status.state === 'idle'" class="relay-actions">
        <button type="button" class="button" :disabled="busy" @click="downloadNext">
          <i class="material-symbols">download</i>
          {{ $t('relay.next', { n: status.current }) }}
        </button>
        <button type="button" class="button button--flat" :disabled="busy" @click="showRedownload = !showRedownload">
          {{ $t('relay.redownload') }}
        </button>
      </div>
      <div v-if="status.state === 'idle' && showRedownload" class="relay-inline-form">
        <label class="relay-label" for="relay-redownload-index">{{ $t('relay.redownloadIndex') }}</label>
        <input
          id="relay-redownload-index"
          v-model.number="redownloadIndex"
          class="input"
          type="number"
          min="1"
          :max="status.total"
          step="1"
          :disabled="busy"
        />
        <button
          type="button"
          class="button"
          :disabled="busy || !isConfirmed(redownloadIndex)"
          @click="redownloadPart"
        >
          {{ $t('relay.redownloadGo') }}
        </button>
        <p class="relay-help">{{ $t('relay.redownloadHelp') }}</p>
      </div>

      <div v-if="status.state === 'finished'" class="relay-finished">
        <p>
          <i class="material-symbols">check_circle</i>
          {{ $t('relay.finished', { name: manifestName }) }}
        </p>
        <button type="button" class="button button--flat" @click="openFiles">
          <i class="material-symbols">folder_open</i>
          {{ $t('relay.openFiles') }}
        </button>
        <button type="button" class="button button--flat" :disabled="busy" @click="clearFinished">
          {{ $t('relay.clear') }}
        </button>
      </div>

      <div v-if="status.state !== 'finished'" class="relay-actions relay-actions--end">
        <button type="button" class="button button--flat" :disabled="busy" @click="cancelTask">
          {{ $t('relay.cancel') }}
        </button>
      </div>

      <div class="relay-parts" :aria-label="$t('relay.task.confirmed')">
        <span
          v-for="i in status.total"
          :key="i"
          class="relay-part"
          :class="{
            'relay-part--done': isConfirmed(i),
            'relay-part--current': i === status.current && status.state !== 'finished',
          }"
          :title="$t('relay.partTitle', { n: i, state: partStateLabel(i) })"
          >{{ i }}</span
        >
      </div>
    </div>
  </div>
</template>

<script>
import { getters, mutations, state } from "@/store/index.ts";
import { relayApi } from "@/api/index.js";
import { notify } from "@/notify/index.ts";
import ProgressBar from "@/components/ProgressBar.vue";
import Errors from "@/views/Errors.vue";
import { getHumanReadableFilesize } from "@/utils/filesizes.js";
import { copyToClipboard } from "@/utils/clipboard.js";
import { goToItem } from "@/utils/url.js";

const NO_TASK = Object.freeze({ state: "none", confirmed: [], hashes: [] });
const POLL_MS = 1000;

export default {
  name: "RelayDownload",
  components: {
    ProgressBar,
    Errors,
  },
  data() {
    return {
      status: { ...NO_TASK },
      form: {
        url: "",
        source: "",
        dir: "/relay",
        name: "",
        // Empty means "computed from the free space" (the server's default);
        // Preview fills the suggested value in so the number is visible.
        chunkSizeMB: "",
        reserveMB: 1024,
        safetyFactor: 50,
        headers: "",
      },
      showAdvanced: false,
      formError: "",
      preview: null,
      busy: false,
      pollTimer: null,
      // Sequence number of the latest status request; responses to older ones
      // are dropped so a slow poll cannot overwrite the answer of an action.
      pollSeq: 0,
      startNext: true,
      showChangeUrl: false,
      newUrl: "",
      showRedownload: false,
      redownloadIndex: 1,
    };
  },
  computed: {
    isAdmin() {
      return getters.isAdmin();
    },
    sourceNames() {
      const info = state.sources?.info;
      return info && Object.keys(info).length > 0 ? Object.keys(info) : [];
    },
    // Literal keys on purpose: the i18n checker type-checks every t() call.
    stateLabel() {
      switch (this.status.state) {
        case "idle":
          return this.$t("relay.states.idle");
        case "downloading":
          return this.$t("relay.states.downloading");
        case "ready":
          return this.$t("relay.states.ready");
        case "error":
          return this.$t("relay.states.error");
        case "finished":
          return this.$t("relay.states.finished");
        default:
          return this.status.state;
      }
    },
    progressText() {
      const part = this.status.currentPart;
      if (!part?.size) {
        return "";
      }
      const percent = Math.min(100, Math.floor((this.status.downloadedBytes / part.size) * 100));
      return this.$t("relay.progress", {
        done: this.human(this.status.downloadedBytes),
        total: this.human(part.size),
        percent,
      });
    },
    manifestName() {
      return `${this.status.name}.manifest.json`;
    },
  },
  watch: {
    // Start or stop polling whenever a task appears or disappears.
    "status.state"(taskState) {
      if (taskState === "none") {
        this.stopPolling();
      } else {
        this.startPolling();
      }
    },
    // Keep the redownload input inside the valid range as the task changes.
    "status.total"(total) {
      if (this.redownloadIndex > total) {
        this.redownloadIndex = Math.max(1, total);
      }
    },
  },
  mounted() {
    if (this.isAdmin) {
      this.refresh();
      this.pickDefaultSource();
    }
  },
  beforeUnmount() {
    this.stopPolling();
  },
  methods: {
    pickDefaultSource() {
      if (!this.form.source) {
        this.form.source = state.sources?.current || this.sourceNames[0] || "";
      }
    },
    human(bytes) {
      const n = Number(bytes) || 0;
      return getHumanReadableFilesize(n);
    },
    // Opens the task folder in a new tab so this page keeps polling.
    openFiles() {
      goToItem(this.status.source, this.status.dir || "/", null, true);
    },
    isConfirmed(i) {
      return Array.isArray(this.status.confirmed) && this.status.confirmed.includes(Number(i));
    },
    partStateLabel(i) {
      if (this.isConfirmed(i)) {
        return this.$t("relay.states.confirmed");
      }
      if (i === this.status.current && this.status.state !== "finished") {
        return this.stateLabel;
      }
      return this.$t("relay.states.pending");
    },
    startPolling() {
      if (this.pollTimer) {
        return;
      }
      this.pollTimer = setInterval(() => {
        this.refresh(true);
      }, POLL_MS);
    },
    stopPolling() {
      // Also invalidates whichever request is still in flight (see refresh()).
      this.pollSeq += 1;
      if (this.pollTimer) {
        clearInterval(this.pollTimer);
        this.pollTimer = null;
      }
    },
    async refresh(quiet = false) {
      // Only the newest request may write the status: a poll sent before an
      // action must not overwrite the refresh that follows it.
      const seq = ++this.pollSeq;
      let status;
      try {
        status = await relayApi.status();
      } catch (error) {
        if (!quiet && seq === this.pollSeq) {
          notify.showError(error?.message || String(error));
        }
        return;
      }
      if (seq !== this.pollSeq) {
        return;
      }
      this.status = status;
    },
    // Headers are typed one per line as "Name: Value" and sent as a JSON object.
    parseHeaders() {
      const text = (this.form.headers || "").trim();
      if (!text) {
        return {};
      }
      const headers = {};
      for (const rawLine of text.split(/\r?\n/)) {
        const line = rawLine.trim();
        if (!line) {
          continue;
        }
        const sep = line.indexOf(":");
        if (sep <= 0 || sep === line.length - 1) {
          return null;
        }
        const name = line.slice(0, sep).trim();
        const value = line.slice(sep + 1).trim();
        if (!name || /[\r\n]/.test(value)) {
          return null;
        }
        headers[name] = value;
      }
      return headers;
    },
    validate() {
      if (!this.form.url) {
        return this.$t("relay.validation.urlRequired");
      }
      if (!this.form.source) {
        return this.$t("relay.validation.sourceRequired");
      }
      if (!this.form.dir) {
        return this.$t("relay.validation.dirRequired");
      }
      if (this.parseHeaders() === null) {
        return this.$t("relay.validation.headersInvalid");
      }
      return "";
    },
    buildOptions(dryRun) {
      // Whole MB only: the backend decodes these into ints and would reject a
      // fraction as "not valid JSON".
      const wholeMB = (value) => Math.round(Math.max(0, Number(value) || 0));
      const options = {
        url: this.form.url,
        source: this.form.source,
        dir: this.form.dir,
        chunkSizeMB: wholeMB(this.form.chunkSizeMB),
        reserveMB: wholeMB(this.form.reserveMB),
        safetyFactor: Math.min(100, Math.max(0, Number(this.form.safetyFactor) || 0)) / 100,
        dryRun,
      };
      if (this.form.name) {
        options.name = this.form.name;
      }
      const headers = this.parseHeaders();
      if (headers && Object.keys(headers).length > 0) {
        options.headers = headers;
      }
      return options;
    },
    // run wraps an API action: clears errors, refreshes status and reports failures.
    async run(action) {
      this.busy = true;
      try {
        await action();
        await this.refresh();
      } catch (error) {
        notify.showError(error?.message || String(error));
      } finally {
        this.busy = false;
      }
    },
    onPreview() {
      const error = this.validate();
      this.formError = error;
      if (error) {
        return;
      }
      this.preview = null;
      this.run(async () => {
        this.preview = await relayApi.start(this.buildOptions(true));
        // Show the default instead of an empty field: the server computed it
        // from the free space (and the file size) during this dry run.
        if (!Number(this.form.chunkSizeMB) && this.preview?.chunk > 0) {
          this.form.chunkSizeMB = Math.max(1, Math.round(this.preview.chunk / (1024 * 1024)));
        }
      });
    },
    onSubmit() {
      const error = this.validate();
      this.formError = error;
      if (error) {
        return;
      }
      this.run(async () => {
        await relayApi.start(this.buildOptions(false));
        this.preview = null;
        this.showAdvanced = false;
      });
    },
    downloadNext() {
      this.run(() => relayApi.next());
    },
    retryCurrent() {
      this.showChangeUrl = false;
      this.run(() => relayApi.retry(0));
    },
    redownloadPart() {
      const part = Number(this.redownloadIndex);
      if (!this.isConfirmed(part)) {
        return;
      }
      this.run(() => relayApi.retry(part));
      this.showRedownload = false;
    },
    applyNewUrl() {
      const url = this.newUrl.trim();
      if (!url) {
        return;
      }
      this.run(async () => {
        await relayApi.changeURL(url);
        this.newUrl = "";
        this.showChangeUrl = false;
      });
    },
    confirmPart() {
      const part = this.status.currentPart;
      if (!part) {
        return;
      }
      mutations.showPrompt({
        name: "generic",
        props: {
          title: this.$t("relay.confirmTitle"),
          body: this.$t("relay.confirmBody", {
            name: part.fileName,
            size: this.human(part.size),
            hash: part.sha256 || "",
          }),
          buttons: [
            {
              label: this.$t("general.cancel"),
              className: "button--grey",
              action: () => mutations.closeTopPrompt(),
            },
            {
              label: this.$t("relay.confirm"),
              className: "button--red",
              action: async () => {
                mutations.closeTopPrompt();
                this.run(() => relayApi.confirm(this.startNext));
              },
            },
          ],
        },
      });
    },
    cancelTask() {
      mutations.showPrompt({
        name: "generic",
        props: {
          title: this.$t("relay.cancelTitle"),
          body: this.$t("relay.cancelBody"),
          buttons: [
            {
              label: this.$t("general.cancel"),
              className: "button--grey",
              action: () => mutations.closeTopPrompt(),
            },
            {
              label: this.$t("relay.cancel"),
              className: "button--red",
              action: async () => {
                mutations.closeTopPrompt();
                this.run(() => relayApi.cancel());
              },
            },
          ],
        },
      });
    },
    // A finished task has nothing left to delete, so no confirmation is needed.
    clearFinished() {
      this.run(() => relayApi.cancel());
    },
    // The shared helper falls back to execCommand on insecure origins (http:// by
    // IP or LAN), where navigator.clipboard does not exist.
    copyHash() {
      const hash = this.status.currentPart?.sha256;
      if (hash) {
        copyToClipboard(hash);
      }
    },
  },
};
</script>

<style scoped>
.relay-download {
  max-width: 60rem;
  margin: auto;
  width: 100%;
}

.relay-form {
  display: flex;
  flex-direction: column;
  gap: 1em;
}

.relay-field {
  display: flex;
  flex-direction: column;
  gap: 0.35em;
  margin-top: 0.5em;
}

.relay-row {
  display: flex;
  flex-wrap: wrap;
  gap: 1em;
}

.relay-row > .relay-field {
  flex: 1 1 14rem;
}

.relay-field--wide {
  flex-basis: 100%;
}

.relay-label {
  font-size: 0.85em;
  color: var(--textSecondary);
}

.relay-headers {
  font-family: monospace;
  font-size: 0.85em;
}

.relay-help {
  margin: 0;
  font-size: 0.8em;
  color: var(--textSecondary);
}

.relay-advanced-toggle {
  align-self: flex-start;
  display: inline-flex;
  align-items: center;
  gap: 0.25em;
}

/* Reuse the existing expand_more glyph instead of adding a new icon to the subset. */
.relay-advanced-toggle .material-symbols {
  transition: transform 0.2s ease;
}

.relay-advanced-toggle--open .material-symbols {
  transform: rotate(180deg);
}

.relay-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.75em;
  margin-top: 1em;
}

.relay-actions--end {
  margin-top: 1.5em;
}

.relay-error,
.relay-warn {
  display: flex;
  align-items: center;
  gap: 0.4em;
  margin: 0.5em 0 0;
  color: var(--red, #d32f2f);
}

.relay-warn {
  color: var(--textSecondary);
}

.relay-error-box {
  margin-top: 1em;
}

.relay-preview {
  display: flex;
  align-items: center;
  gap: 0.5em;
  padding: 0.6em 0.8em;
  border-radius: 6px;
  background: var(--surfaceSecondary);
}

.relay-info {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: 0.35em 1.25em;
  margin: 0;
}

.relay-info dt {
  color: var(--textSecondary);
}

.relay-info dd {
  margin: 0;
  word-break: break-all;
}

.relay-state {
  display: inline-block;
  padding: 0.1em 0.6em;
  border-radius: 1em;
  font-size: 0.85em;
  background: var(--surfaceSecondary);
}

.relay-state--downloading {
  background: var(--primaryColor);
  color: #fff;
}

.relay-state--ready {
  background: var(--green, #2e7d32);
  color: #fff;
}

.relay-state--error {
  background: var(--red, #d32f2f);
  color: #fff;
}

.relay-state--finished {
  background: var(--green, #2e7d32);
  color: #fff;
}

.relay-progress {
  margin-top: 1em;
}

.relay-speed {
  margin: 0.3em 0 0;
  text-align: right;
  color: var(--textSecondary);
  font-size: 0.85em;
}

.relay-ready {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 0.75em;
  margin-top: 1em;
  padding: 1em;
  border-radius: 6px;
  background: var(--surfaceSecondary);
}

.relay-part-file {
  display: flex;
  align-items: center;
  gap: 0.5em;
  word-break: break-all;
}

.relay-part-size {
  color: var(--textSecondary);
}

.relay-hash {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 0.5em;
  font-size: 0.85em;
}

.relay-hash code {
  word-break: break-all;
}

.relay-hash-label {
  color: var(--textSecondary);
}

.relay-copy {
  display: inline-flex;
  align-items: center;
  padding: 0.2em;
  border: none;
  background: transparent;
  cursor: pointer;
  color: var(--textSecondary);
}

.relay-check {
  display: inline-flex;
  align-items: center;
  gap: 0.4em;
}

.relay-inline-form {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.75em;
  margin-top: 0.75em;
}

.relay-inline-form .input {
  flex: 1 1 16rem;
}

.relay-finished {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.75em;
  margin-top: 1em;
}

.relay-finished p {
  display: flex;
  align-items: center;
  gap: 0.4em;
  flex-basis: 100%;
  margin: 0;
}

.relay-parts {
  display: flex;
  flex-wrap: wrap;
  gap: 0.3em;
  margin-top: 1.5em;
}

.relay-part {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 2em;
  padding: 0.15em 0.4em;
  border-radius: 4px;
  font-size: 0.8em;
  background: var(--surfaceSecondary);
  color: var(--textSecondary);
}

.relay-part--done {
  background: var(--green, #2e7d32);
  color: #fff;
}

.relay-part--current {
  outline: 2px solid var(--primaryColor);
  color: var(--textPrimary);
}
</style>
