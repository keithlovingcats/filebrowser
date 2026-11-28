<template>
  <div class="merge-tool">
    <div class="card padding-normal">
      <div class="card-title">
        <h1>{{ $t("mergeParts.title") }}</h1>
        <p class="description">{{ $t("tools.mergeParts.description") }}</p>
      </div>

      <div class="merge-row">
        <div class="merge-field">
          <label class="merge-label" for="merge-source">{{ $t("general.source") }}</label>
          <select id="merge-source" v-model="source" class="input" :disabled="busy">
            <option v-for="name in sourceNames" :key="name" :value="name">{{ name }}</option>
          </select>
        </div>
        <div class="merge-field merge-field--grow">
          <label class="merge-label" for="merge-dir">{{ $t("mergeParts.folder") }}</label>
          <input
            id="merge-dir"
            v-model.trim="dir"
            class="input"
            placeholder="/"
            :disabled="busy"
            @keydown.enter="scan"
          />
        </div>
        <button type="button" class="button merge-scan" :disabled="busy || !dir" @click="scan">
          {{ $t("mergeParts.scan") }}
        </button>
      </div>
      <p class="merge-help">{{ $t("mergeParts.scanHelp") }}</p>

      <p v-if="error" class="merge-error" role="alert">{{ error }}</p>

      <div v-if="groups" class="merge-groups">
        <p v-if="groups.length === 0" class="merge-help">{{ $t("mergeParts.noParts") }}</p>
        <div v-for="group in groups" :key="group.base" class="merge-group">
          <i class="material-symbols">insert_drive_file</i>
          <div class="merge-group-text">
            <span class="merge-group-name">{{ group.base }}</span>
            <span class="merge-group-meta">
              {{ $t("mergeParts.groupCount", { count: group.parts.length }) }}
              <template v-if="group.missing.length"> · {{ $t("mergeParts.groupMissing", { list: group.missing.join(", ") }) }}</template>
            </span>
          </div>
          <button
            type="button"
            class="button button--flat"
            :disabled="group.missing.length > 0"
            :title="group.missing.length ? $t('mergeParts.missingHelp', { list: group.missing.join(', ') }) : ''"
            @click="merge(group)"
          >
            {{ $t("mergeParts.start") }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<script>
import { mutations, state } from "@/store/index.ts";
import { resourcesApi } from "@/api/index.js";
import { groupParts } from "@/utils/partFiles.js";

// The sidebar entry for merging: pick the folder that holds the parts, see
// them grouped by file name, and start the merge prompt for one group. The
// prompt (components/prompts/MergeParts.vue) does the actual work; this page
// only replaces "select the .partNNNN files in the listing and right-click".
export default {
  name: "MergePartsTool",
  data() {
    return {
      source: state.req?.source || state.sources?.current || "",
      dir: state.req?.path || "/",
      groups: null,
      error: "",
      busy: false,
    };
  },
  computed: {
    sourceNames() {
      const info = state.sources?.info;
      return info && Object.keys(info).length > 0 ? Object.keys(info) : [];
    },
  },
  mounted() {
    // The folder being browsed when the entry was clicked is the usual one.
    this.scan();
  },
  methods: {
    async scan() {
      if (!this.source || !this.dir) {
        return;
      }
      this.busy = true;
      this.error = "";
      this.groups = null;
      try {
        const listing = await resourcesApi.fetchFiles(this.source, this.dir);
        const files = (listing?.items || []).filter((item) => item && item.type !== "directory" && !item.isDir);
        this.groups = groupParts(files);
      } catch (error) {
        this.error = error?.message || String(error);
      } finally {
        this.busy = false;
      }
    },
    merge(group) {
      const folder = this.dir.endsWith("/") ? this.dir : `${this.dir}/`;
      mutations.showPrompt({
        name: "mergeParts",
        props: {
          items: group.parts.map((item) => ({
            path: item.path || `${folder}${item.name}`,
            name: item.name,
            source: this.source,
          })),
        },
      });
    },
  },
};
</script>

<style scoped>
.merge-tool {
  max-width: 60rem;
  margin: auto;
  width: 100%;
}

.merge-row {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-end;
  gap: 1em;
}

.merge-field {
  display: flex;
  flex-direction: column;
  gap: 0.35em;
}

.merge-field--grow {
  flex: 1 1 16rem;
}

.merge-label {
  font-size: 0.85em;
  color: var(--textSecondary);
}

.merge-scan {
  flex-shrink: 0;
}

.merge-help {
  margin: 0.5em 0 0;
  font-size: 0.85em;
  color: var(--textSecondary);
}

.merge-error {
  margin: 0.5em 0 0;
  color: var(--red, #d32f2f);
}

.merge-groups {
  display: flex;
  flex-direction: column;
  gap: 0.5em;
  margin-top: 1em;
}

.merge-group {
  display: flex;
  align-items: center;
  gap: 0.75em;
  padding: 0.5em 0.75em;
  border: 1px solid var(--divider);
  border-radius: 0.5em;
}

.merge-group-text {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-width: 0;
}

.merge-group-name {
  word-break: break-all;
}

.merge-group-meta {
  font-size: 0.85em;
  color: var(--textSecondary);
}
</style>
