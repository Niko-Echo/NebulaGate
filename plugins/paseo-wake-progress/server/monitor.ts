import {get as secureGet} from "node:https";
import {get as localGet} from "node:http";
function directStatus(url:string, token:string, signal:AbortSignal):Promise<{status:number,data:RawGatewayWakeStatus}> {
  return new Promise((resolve,reject)=>{
    const get=url.startsWith("https:")?secureGet:localGet;
    const req=get(url,{agent:false,signal,headers:{Authorization:"Bearer "+token,Accept:"application/json"}},res=>{
      let body="";
      res.setEncoding("utf8");
      res.on("data",part=>{body+=part;if(body.length>16384)req.destroy(new Error("status too large"))});
      res.on("error",reject);
      res.on("end",()=>{try{resolve({status:res.statusCode||0,data:res.statusCode===200?JSON.parse(body):{}})}catch(e){reject(e)}});
    });
    req.on("error",reject);
  });
}
import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import type { WakePhase, WakeProgressEvent } from "../shared/contracts.js";

export interface HostGatewayCredentials {
  /** Base /v1 endpoint, e.g. https://node.tail123.ts.net/v1 or http://127.0.0.1:47834/v1 */
  baseV1Url: string;
  /** Bearer token kept strictly in host process memory; never logged or serialized to clients. */
  bearerToken: string;
  /** OpenCode provider IDs in opencode.json whose baseURL points to this NebulaGate gateway. */
  matchedOpenCodeProviders: readonly string[];
}

export interface RawGatewayWakeStatus {
  schema?: number;
  state?: string;
  mode?: string;
  stage?: string;
  percent?: number;
  elapsed?: number;
  detail?: string;
}

const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "::1"]);

export function validateGatewayV1Url(raw: string): string | null {
  const trimmed = raw.trim().replace(/\/+$/, "");
  if (!trimmed) return null;
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return null;
  }
  if (parsed.username || parsed.password || parsed.search || parsed.hash) {
    return null;
  }
  const isHttps = parsed.protocol === "https:";
  const isLoopbackHttp = parsed.protocol === "http:" && LOOPBACK_HOSTS.has(parsed.hostname.toLowerCase());
  if (!isHttps && !isLoopbackHttp) {
    return null;
  }
  let p = parsed.pathname.replace(/\/+$/, "");
  if (p === "/mcp") {
    p = "/v1";
  } else if (!p.endsWith("/v1")) {
    return null;
  }
  return `${parsed.origin}${p}`;
}

async function readSecretFile(filePath: string): Promise<string | null> {
  const clean = filePath.trim();
  if (!clean) return null;
  const resolved = clean.startsWith("~/") ? path.join(os.homedir(), clean.slice(2)) : clean;
  try {
    const stat = await fs.lstat(resolved);
    if (!stat.isFile() || stat.size <= 0 || stat.size > 1024) return null;
    const raw = (await fs.readFile(resolved, "utf8")).trim();
    if (!raw || raw.length > 512 || /[\s\x00-\x1f]/.test(raw)) return null;
    return raw;
  } catch {
    return null;
  }
}

function extractOpenCodeProviderCreds(configObj: unknown): {
  url?: string;
  key?: string;
  keyFile?: string;
  providerIds: string[];
} {
  if (!configObj || typeof configObj !== "object") return { providerIds: [] };
  const root = configObj as Record<string, unknown>;
  const providers = (root.provider ?? root.providers) as Record<string, unknown> | undefined;
  if (!providers || typeof providers !== "object") return { providerIds: [] };

  let chosenUrl: string | undefined;
  let chosenKey: string | undefined;
  let chosenKeyFile: string | undefined;
  const providerIds: string[] = [];

  const target = providers.launcher ? "launcher" : String(root.model ?? "").split("/")[0];
  for (const [providerId, entry] of Object.entries(providers)) {
    if (!target || providerId !== target) continue;
    if (!entry || typeof entry !== "object") continue;
    const rec = entry as Record<string, unknown>;
    const options = (rec.options ?? rec.settings ?? {}) as Record<string, unknown>;
    const rawUrl = typeof options.baseURL === "string" ? options.baseURL : typeof rec.baseURL === "string" ? rec.baseURL : "";
    const validUrl = validateGatewayV1Url(rawUrl);
    if (!validUrl) continue;
    const rawPort = process.env.NEBULAGATE_PORT ?? "";
    const port = /^[0-9]{1,5}$/.test(rawPort) && +rawPort >= 1 && +rawPort <= 65535 ? +rawPort : 47834;
    const local = new URL(validUrl);
    const isGateway = /^http:\/\/(127\.0\.0\.1|localhost)(:\d+)?\/v1$/.test(validUrl) && Number(local.port || 80) === port;
    if (!/^https:\/\/[a-z0-9.-]+\.ts\.net\/v1$/i.test(validUrl) && !isGateway) {
      continue;
    }
    if (chosenUrl && validUrl !== chosenUrl) continue;
    providerIds.push(providerId);
    if (!chosenUrl) {
      chosenUrl = validUrl;
      const rawKey = typeof options.apiKey === "string" ? options.apiKey : typeof rec.apiKey === "string" ? rec.apiKey : "";
      if (rawKey.startsWith("{file:") && rawKey.endsWith("}")) {
        chosenKeyFile = rawKey.slice(6, -1);
      } else if (rawKey.startsWith("{env:") && rawKey.endsWith("}")) {
        const envName = rawKey.slice(5, -1).trim();
        const envVal = process.env[envName]?.trim();
        if (envVal) chosenKey = envVal;
      } else if (rawKey && !rawKey.includes("{")) {
        chosenKey = rawKey;
      }
    }
  }
  return { url: chosenUrl, key: chosenKey, keyFile: chosenKeyFile, providerIds };
}

export function isAgentTargetingNebulaGate(
  agent: { provider?: string | null; model?: string | null },
  creds: Pick<HostGatewayCredentials, "matchedOpenCodeProviders">,
): boolean {
  const provider = (agent.provider ?? "").trim().toLowerCase();
  const model = (provider.startsWith("opencode/") ? provider.slice(9) : agent.model?.trim() || "").replace(/^opencode\//,"");
  return (provider === "opencode" || provider.startsWith("opencode/")) && model.includes("/") &&
    creds.matchedOpenCodeProviders.includes(model.split("/")[0]);
}

/**
 * Resolves NebulaGate gateway /v1 URL and bearer token strictly on the Mac daemon host.
 * Never transmits or logs the bearer token.
 */
export async function resolveHostCredentials(): Promise<HostGatewayCredentials | null> {
  const home = os.homedir();

  // 1. Explicit host environment variables or NebulaGate host config dir (~/.config/nebulagate/host.json)
  // Resolve URL and key as one record, never borrow credentials from another provider.
  let text: string;
  try { text=await fs.readFile(path.join(home,".config","opencode","opencode.json"),"utf8") }
  catch { return null }
  let found: ReturnType<typeof extractOpenCodeProviderCreds>;
  try { found=extractOpenCodeProviderCreds(JSON.parse(text)) } catch { return null }
  const matchedProviders=found.providerIds;
  const baseV1Url=found.url;
  const bearer=found.key || (found.keyFile ? await readSecretFile(found.keyFile) : null);

  if (!baseV1Url || !bearer || bearer.length < 4 || /[\s\x00-\x1f]/.test(bearer)) {
    return null;
  }
  return {
    baseV1Url,
    bearerToken: bearer,
    matchedOpenCodeProviders: Array.from(matchedProviders),
  };
}

export async function fetchWakeStatus(
  creds: HostGatewayCredentials,
  signal: AbortSignal,

): Promise<{ ok: true; data: RawGatewayWakeStatus } | { ok: false; status: number; disconnected: boolean }> {
  const controller = new AbortController();
  const onAbort = () => controller.abort();
  signal.addEventListener("abort", onAbort, { once: true });
  const timeout = setTimeout(() => controller.abort(), 3500);
  try {
    const {status,data:json}=await directStatus(creds.baseV1Url+"/wake/status",creds.bearerToken,controller.signal);
    if(status!==200)return {ok:false,status,disconnected:false};
    if (json?.schema !== 1) return {ok:false,status:404,disconnected:false};
    return { ok: true, data: json };
  } catch {
    return { ok: false, status: 0, disconnected: true };
  } finally {
    clearTimeout(timeout);
    signal.removeEventListener("abort", onAbort);
  }
}

export interface AgentColdTrackerState {
  sawColdStart: boolean;
  readyFlashed: boolean;
  seq: number;
  lastPhase: WakePhase;
  lastPercent: number;
  lastStage: string;
  lastElapsed: number;
  lastDetail: string;
}

export function createTrackerState(): AgentColdTrackerState {
  return {
    sawColdStart: false,
    readyFlashed: false,
    seq: 0,
    lastPhase: "hidden",
    lastPercent: 0,
    lastStage: "",
    lastElapsed: 0,
    lastDetail: "",
  };
}

/**
 * Pure state transition for one active agent turn:
 * - Hot requests (where first probe already sees state === "ready" and sawColdStart === false)
 *   return phase "hidden" and stop polling immediately!
 * - Cold requests emit "waking" updates, then emit "ready_flash" once when transitioning to "ready",
 *   and then stop polling.
 * - Blocked / paused / cooling / failed / disconnected states emit clear sanitized feedback.
 */
export function stepColdTracker(
  tracker: AgentColdTrackerState,
  agentId: string,
  probe: { ok: true; data: RawGatewayWakeStatus } | { ok: false; status: number; disconnected: boolean },
): { event: WakeProgressEvent | null; stopPolling: boolean } {
  let nextPhase: WakePhase = "hidden";
  let percent = 0;
  let stage = "";
  let elapsed = 0;
  let detail = "";
  let stopPolling = false;

  if (!probe.ok) {
    if (probe.status === 404) {
      // Older gateway without /v1/wake/status: stay silent instead of spamming errors.
      return { event: null, stopPolling: true };
    }
    if (probe.disconnected) {
      if (!tracker.sawColdStart) {
        // Only surface disconnect if a cold turn is actively waiting and gateway cannot be reached.
        nextPhase = "disconnected";
        stage = "连接中断";
        detail = "无法连接 NebulaGate 网关";
      } else {
        nextPhase = "disconnected";
        percent = tracker.lastPercent;
        stage = "连接中断";
        elapsed = tracker.lastElapsed;
        detail = "唤醒期间与网关断线";
      }
    } else if (probe.status === 401 || probe.status === 403) {
      return { event: null, stopPolling: true };
    } else {
      nextPhase = "failed";
      stage = "状态不可用";
      detail = `HTTP ${probe.status}`;
    }
  } else {
    const raw = probe.data;
    const st = String(raw.state ?? "unavailable");
    switch (st) {
      case "ready":
        if (!tracker.sawColdStart) {
          // HOT REQUEST: model was already loaded! Zero UI disturbance, stop polling immediately.
          nextPhase = "hidden";
          stopPolling = true;
        } else if (!tracker.readyFlashed) {
          tracker.readyFlashed = true;
          nextPhase = "ready_flash";
          percent = 100;
          stage = "模型已就绪";
          elapsed = Math.max(tracker.lastElapsed, Number(raw.elapsed ?? 0) | 0);
          stopPolling = true;
        } else {
          nextPhase = "hidden";
          stopPolling = true;
        }
        break;

      case "waking":
        tracker.sawColdStart = true;
        nextPhase = "waking";
        percent = Math.min(99, Math.max(0, Number(raw.percent ?? 0) | 0));
        stage = String(raw.stage || "加载模型").slice(0, 48);
        elapsed = Math.max(0, Number(raw.elapsed ?? 0) | 0);
        break;

      case "paused_manual":
        tracker.sawColdStart = true;
        nextPhase = "paused_manual";
        stage = "唤醒已暂停";
        detail = String(raw.detail || "手动卸载已暂停唤醒").slice(0, 96);
        stopPolling = true;
        break;

      case "paused_game":
        tracker.sawColdStart = true;
        nextPhase = "paused_game";
        stage = "游戏让路中";
        detail = String(raw.detail || "游戏运行中，暂停自动加载").slice(0, 96);
        stopPolling = true;
        break;

      case "cooling":
        tracker.sawColdStart = true;
        nextPhase = "cooling";
        stage = "唤醒冷却中";
        detail = String(raw.detail || "上次唤醒失败，稍后重试").slice(0, 96);
        stopPolling = true;
        break;

      case "failed":
        tracker.sawColdStart = true;
        nextPhase = "failed";
        stage = "加载失败";
        detail = String(raw.detail || "模型加载失败").slice(0, 96);
        stopPolling = true;
        break;

      case "off":
        nextPhase = "off";
        stage = "自动唤醒常关";
        detail = "主机已关闭远程自动唤醒";
        stopPolling = true;
        break;

      case "standby":
        // Turn just started on client, request may still be in flight to gateway (<1.5s). Keep polling briefly.
        nextPhase = "hidden";
        stopPolling = tracker.sawColdStart;
        break;

      default:
        nextPhase = "hidden";
        stopPolling = true;
        break;
    }
  }

  const changed =
    nextPhase !== tracker.lastPhase ||
    percent !== tracker.lastPercent ||
    stage !== tracker.lastStage ||
    elapsed !== tracker.lastElapsed ||
    detail !== tracker.lastDetail;

  tracker.lastPhase = nextPhase;
  tracker.lastPercent = percent;
  tracker.lastStage = stage;
  tracker.lastElapsed = elapsed;
  tracker.lastDetail = detail;

  if (!changed) {
    return { event: null, stopPolling };
  }
  tracker.seq += 1;
  return {
    event: {
      agentId,
      phase: nextPhase,
      percent,
      stage,
      elapsedSec: elapsed,
      ...(detail ? { detail } : {}),
      seq: tracker.seq,
    },
    stopPolling,
  };
}
