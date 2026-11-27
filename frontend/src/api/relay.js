import { getApiPath } from "@/utils/url.js";
import { fetchJSON } from "./utils.ts";

// Relay (staged part download) API, see todo.md section 9 and 18.4.
// All download routes are admin-only on the backend. Errors propagate to the
// caller so the status poller can stay quiet while actions can notify.

/**
 * @typedef {Object} RelayPartInfo
 * @property {number} index
 * @property {string} fileName
 * @property {number} size
 * @property {string | null} sha256
 *
 * @typedef {Object} RelayStatus
 * @property {"none"|"idle"|"downloading"|"ready"|"error"|"finished"} state
 * @property {number} current
 * @property {number} total
 * @property {number} chunk
 * @property {number} size
 * @property {string} name
 * @property {string} originalName
 * @property {string} dir
 * @property {string} source
 * @property {string} urlHost
 * @property {number[]} confirmed
 * @property {(string | null)[]} hashes
 * @property {RelayPartInfo | null} currentPart
 * @property {number} downloadedBytes
 * @property {number} speedBps
 * @property {number} retries
 * @property {string | null} error
 * @property {number} freeBytes
 * @property {number} resumeCurrent
 * @property {{ hasEtag: boolean, hasLastModified: boolean }} validators
 */

/**
 * POST /api/relay/<path> with a JSON body (or none).
 * @template T
 * @param {string} path
 * @param {Record<string, unknown>} [body]
 * @returns {Promise<T>}
 */
function post(path, body) {
  return fetchJSON(getApiPath(`relay/${path}`), {
    method: "POST",
    body: body === undefined ? undefined : JSON.stringify(body),
  });
}

/** GET /api/relay/status — the redacted task view; never contains the URL or headers. */
export async function status() {
  return fetchJSON(getApiPath("relay/status"));
}

/**
 * POST /api/relay/start — probe the upstream and create the task, or preview with dryRun.
 * @param {{ url: string, source: string, dir: string, name?: string, headers?: Record<string, string>,
 *           chunkSizeMB?: number, reserveMB?: number, safetyFactor?: number, dryRun?: boolean }} options
 */
export async function start(options) {
  return post("start", options);
}

/** POST /api/relay/next — start downloading the current part. */
export async function next() {
  return post("next");
}

/** POST /api/relay/confirm — delete the ready part; optionally start the next one. */
export async function confirm(startNext) {
  return post("confirm", { startNext });
}

/** POST /api/relay/retry — 0 retries the failed current part; n re-downloads confirmed part n. */
export async function retry(part = 0) {
  return post("retry", { part });
}

/**
 * POST /api/relay/url — swap the upstream URL (expired signed links).
 * @param {string} url
 * @param {Record<string, string>} [headers] when provided, replaces the stored headers
 */
export async function changeURL(url, headers) {
  const body = { url };
  if (headers !== undefined) body.headers = headers;
  return post("url", body);
}

/** POST /api/relay/cancel — stop and remove the task, its parts, manifest and state. */
export async function cancel() {
  return post("cancel");
}

/**
 * POST /api/relay/merge — join parts back into the original file (login-only).
 * Returns {id, state:"running", ...}. A 428 means: no manifest, resend with
 * skipManifestCheck:true after the user accepted the risk (FR-22).
 * @param {{ source: string, dir: string, parts: string[], outputName?: string, deleteParts?: boolean,
 *           deleteWhileMerging?: boolean, skipManifestCheck?: boolean }} options
 */
export async function merge(options) {
  return post("merge", options);
}

/** GET /api/relay/merge/status?id=… */
export async function mergeStatus(id) {
  return fetchJSON(getApiPath("relay/merge/status", { id }));
}
