import type { WakeProgressEvent } from "../shared/contracts.js";

export function createWakeStore(agentId: string, now = Date.now) {
  const listeners = new Set<() => void>();
  let event: WakeProgressEvent | null = null;
  let seq = -1, start = 0, from = 0, target = 0, expiry = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  function publish(next: WakeProgressEvent | null) {
    event = next;
    for (const notify of listeners) notify();
  }
  function frame(at = now()) {
    const ready = event?.phase === "ready_flash";
    const elapsed = Math.max(0, at - start);
    const t = Math.min(1, elapsed / (ready ? 350 : 1550));
    const shrink = ready ? Math.min(1, Math.max(0, (elapsed - 1350) / 200)) : 0;
    return {
      percent: from + (target - from) * (1 - (1 - t) ** (ready ? 3 : 1.4)),
      scale: 1 - shrink * shrink * (3 - 2 * shrink),
      moving: ready || t < 1,
    };
  }
  function clear() {
    clearTimeout(timer);
    publish(null);
  }
  function reset() {
    seq = -1;
    clear();
  }
  function receive(next: WakeProgressEvent) {
    if (next.agentId !== agentId || next.seq <= seq) return;
    seq = next.seq;
    if (!next.round || next.phase === "hidden") return clear();
    const at = now();
    const ready = next.phase === "ready_flash";
    const same = event?.round === next.round && at < expiry;
    from = same ? frame(at).percent : 0;
    target = ready ? 100 : Math.max(from, Math.min(99, next.percent));
    start = at - (next.ageMs ?? 0);
    expiry = start + (ready ? 1550 : next.phase === "waking" ? 205000 : 6500);
    if (expiry <= at) return clear();
    clearTimeout(timer);
    timer = setTimeout(clear, expiry - at);
    publish(next);
  }
  return {
    receive, frame, reset,
    read: (round?: string) => (!round || event?.round === round) && now() < expiry ? event : null,
    listen(fn: () => void) {
      listeners.add(fn);
      return () => { listeners.delete(fn); };
    },
  };
}
