import type { PluginHookContext } from "@getpaseo/plugin/server"; type PaseoApi = PluginHookContext["paseo"];
import type { PluginServerContext } from "@getpaseo/plugin/server";
import { randomUUID } from "node:crypto";
import { wakePluginSettings, watchWakeProgress, type WakeProgressEvent } from "./shared/contracts.js";
import {
  createTrackerState,
  fetchWakeStatus,
  isAgentTargetingNebulaGate,
  resolveHostCredentials,
  stepColdTracker,
} from "./server/monitor.js";

interface ActiveTurnEntry {
  round: string;
  sentAt: number;
  anchored: boolean;
  finished: boolean;
  expiry?: ReturnType<typeof setTimeout>;
  running: boolean;
  turnId: string | null;
  provider: string | null;
  model: string | null;
  lastEvent: WakeProgressEvent | null;
  subscribers: Set<(ev: WakeProgressEvent) => void>;
}

export default function contribute(server: PluginServerContext) {
  const settings = server.registerSettings(wakePluginSettings);
  let enabled = true;
  let pollIntervalMs = 1500;

  const unsubSettings = settings.subscribe((state) => {
    if (state.status === "ready") {
      enabled = state.values.enabled;
      pollIntervalMs = state.values.pollIntervalMs;
    }
  });

  const turns = new Map<string, ActiveTurnEntry>();
  let sequence = 0;
  const pollControllers = new Map<string, AbortController>();

  function getOrCreateEntry(agentId: string): ActiveTurnEntry {
    let entry = turns.get(agentId);
    if (!entry) {
      entry = {
        round: randomUUID(),
        sentAt: 0,
        anchored: false,
        finished: false,
        running: false,
        turnId: null,
        provider: null,
        model: null,
        lastEvent: null,
        subscribers: new Set(),
      };
      turns.set(agentId, entry);
    }
    return entry;
  }

  function broadcast(agentId: string, ev: WakeProgressEvent) {
    const entry = turns.get(agentId);
    if (!entry) return;
    ev = { ...ev, round: entry.round, seq: ++sequence };
    entry.sentAt = Date.now();
    clearTimeout(entry.expiry);
    entry.lastEvent = ev.phase === "hidden" ? null : ev;
    if (entry.lastEvent && ev.phase !== "waking") {
      entry.expiry = setTimeout(() => {
        if (entry.lastEvent !== ev) return;
        entry.lastEvent = null;
        if (!entry.running && !entry.subscribers.size) turns.delete(agentId);
      }, ev.phase === "ready_flash" ? 1550 : 6500);
    }
    for (const push of entry.subscribers) {
      push(ev);
    }
  }

  function stopAgentPoll(agentId: string, emitHidden = false) {
    const ctrl = pollControllers.get(agentId);
    if (ctrl) {
      pollControllers.delete(agentId);
      ctrl.abort();
    }
    const entry = turns.get(agentId);
    if (entry && !emitHidden) {
      entry.lastEvent = null;
    }
    if (emitHidden) {
      broadcast(agentId, {
        agentId,
        phase: "hidden",
        percent: 0,
        stage: "",
        elapsedSec: 0,
        seq: 0,
      });
    }
  }

  function maybeStartAgentPoll(agentId: string, paseoApi?: PaseoApi) {
    const entry = turns.get(agentId);
    if (!enabled || !entry || !entry.running || entry.finished) {
      return;
    }
    if (pollControllers.has(agentId)) {
      return;
    }
    const ctrl = new AbortController();
    pollControllers.set(agentId, ctrl);

    void (async () => {
      const creds = await resolveHostCredentials();
      if (ctrl.signal.aborted) return;
      if (!creds) {
        pollControllers.delete(agentId);
        return;
      }

      if (paseoApi && (!entry.provider || !entry.model)) {
        try {
          const snap = (await paseoApi.agents.ref(agentId).refresh())?.agent;
          if (ctrl.signal.aborted) return;
          if (snap) {
            entry.provider = snap.provider;
            entry.model = snap.model;
          }
        } catch {
          // best-effort snapshot lookup
        }
      }

      if (ctrl.signal.aborted) return;
      if (!isAgentTargetingNebulaGate({ provider: entry.provider, model: entry.model }, creds)) {
        pollControllers.delete(agentId);
        return;
      }

      const tracker = createTrackerState();
      let standbyTicks = 0;

      const until = Date.now()+195000;
      while (enabled && !ctrl.signal.aborted && Date.now()<until) {
        const current = turns.get(agentId);
        if (!current || (!current.running && current.lastEvent?.phase !== "waking")) {
          break;
        }
        const probe = await fetchWakeStatus(creds, ctrl.signal);
        if (ctrl.signal.aborted) break;

        if (probe.ok && probe.data.state === "standby" && !tracker.sawColdStart) {
          standbyTicks += 1;
          // Allow time for OpenCode session startup.
          if (standbyTicks >= 10) {
            break;
          }
        }

        const { event, stopPolling } = stepColdTracker(tracker, agentId, probe);
        if (!current.running && event?.phase !== "ready_flash") {
          stopAgentPoll(agentId,true);
          break;
        }
        // One empty host row per cold turn. Never replace or buffer assistant messages.
        if (event?.phase === "waking" && !entry.anchored && paseoApi) {
          const round = entry.round;
          entry.anchored = true;
          try {
            const timeline = paseoApi.agents.ref(agentId).timeline;
            void timeline?.append?.({
              type: "plugin", id: round, kind: "nebulagate-wake-anchor", version: 1,
              data: { round },
            }).catch(() => undefined);
          } catch {
            // Older hosts retain the pill and badge; never fall back below the text.
          }
        }
        if (event) {
          broadcast(agentId, event);
        }
        if (stopPolling) {
          break;
        }

        await new Promise<void>((resolve) => {
          function finish(){clearTimeout(t);ctrl.signal.removeEventListener("abort",finish);resolve()}
          const t=setTimeout(finish,pollIntervalMs);
          ctrl.signal.addEventListener("abort",finish,{once:true});
        });
      }
      if (pollControllers.get(agentId) === ctrl) {
        entry.finished = true;
        pollControllers.delete(agentId);
        if (entry.lastEvent?.phase === "waking") stopAgentPoll(agentId, true);
      }
    })();
  }

  const offTurnBefore = server.addHook("agent.turn.before", async ({ agent, turnId }, { paseo }) => {
    if (agent.background) return;
    const entry = getOrCreateEntry(agent.id);
    if (turnId && entry.running && entry.turnId === turnId) return;
    if (entry.lastEvent) stopAgentPoll(agent.id,true);
    entry.round = randomUUID();
    entry.anchored = entry.finished = false;
    entry.running = true;
    entry.turnId = turnId;
    entry.provider = agent.provider;
    entry.model = null;
    entry.lastEvent = null;
    stopAgentPoll(agent.id, false);
    maybeStartAgentPoll(agent.id, paseo);
  });

  const offTurnAfter = server.addHook("agent.turn.after", async ({ agent, turnId, outcome }) => {
    const entry = turns.get(agent.id);
    if (!entry?.running || (entry.turnId && entry.turnId !== turnId)) return;
    entry.running = false;
    if (outcome?.kind === "failed" || outcome?.kind === "canceled") {
      stopAgentPoll(agent.id, true);
      return;
    }
    if (entry.lastEvent?.phase === "waking" && pollControllers.has(agent.id)) return;
    if (entry.lastEvent?.phase !== "ready_flash") stopAgentPoll(agent.id, true);
  });

  const offCloseAfter = server.addHook("agent.close.after", async ({ agent }) => {
    stopAgentPoll(agent.id, true);
    turns.delete(agent.id);
  });

  const offArchiveAfter = server.addHook("agent.archive.after", async ({ agent }) => {
    stopAgentPoll(agent.id, true);
    turns.delete(agent.id);
  });

  server.handle(watchWakeProgress, (input, { push, signal, paseo }) => {
    const agentId = input.agentId;
    const entry = getOrCreateEntry(agentId);

    const listener = (ev: WakeProgressEvent) => {
      if (!signal.aborted) {
        void push(ev).catch(() => undefined);
      }
    };
    entry.subscribers.add(listener);
    if (entry.lastEvent) {
      listener({ ...entry.lastEvent, ageMs: Math.max(0, Date.now() - entry.sentAt) });
    }

    // Check if the agent is already mid-turn when the iPhone/Mac tab mounts.
    const round = entry.round;
    if (!entry.running && !entry.lastEvent && !entry.turnId) void (async () => {
      try {
        const snap = (await paseo.agents.ref(agentId).refresh())?.agent;
        if (!signal.aborted && snap && entry.round === round && !entry.turnId && turns.get(agentId) === entry) {
          entry.provider = snap.provider;
          entry.model = snap.model;
          if (snap.status === "running" || snap.status === "initializing") {
            entry.running = true;
            maybeStartAgentPoll(agentId, paseo);
          }
        }
      } catch {
        // Agent ref check is best-effort; turn hooks still drive normal turns.
      }
    })();

    maybeStartAgentPoll(agentId, paseo);

    return () => {
      const current = turns.get(agentId);
      if (current === entry) {
        current.subscribers.delete(listener);
        if (current.subscribers.size === 0 && !current.running && !current.lastEvent) {
          stopAgentPoll(agentId, false);
          turns.delete(agentId);
        }
      }
    };
  });

  return () => {
    unsubSettings();
    offTurnBefore();
    offTurnAfter();
    offCloseAfter();
    offArchiveAfter();
    for (const id of Array.from(pollControllers.keys())) {
      stopAgentPoll(id, false);
    }
    for (const entry of turns.values()) clearTimeout(entry.expiry);
    turns.clear();
  };
}
