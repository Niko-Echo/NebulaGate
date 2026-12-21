import type { WakePhase, WakeProgressEvent } from "../shared/contracts.js";

export function formatWakeBarSummary(ev: WakeProgressEvent): {
  title: string;
  badge: string;
  tone: "accent" | "success" | "warning" | "danger";
  showTrack: boolean;
} {
  switch (ev.phase) {
    case "waking":
      return {
        title: `正在唤醒模型 · ${ev.stage || "加载中"}`,
        badge: `${ev.percent}% · ${ev.elapsedSec}s`,
        tone: "accent",
        showTrack: true,
      };
    case "ready_flash":
      return {
        title: "模型已就绪 · 开始推理",
        badge: `100% · ${ev.elapsedSec}s`,
        tone: "success",
        showTrack: true,
      };
    case "paused_manual":
      return {
        title: ev.detail ? `唤醒已暂停 · ${ev.detail}` : "唤醒已暂停 · 手动卸载暂停",
        badge: "已暂停",
        tone: "warning",
        showTrack: false,
      };
    case "paused_game":
      return {
        title: ev.detail ? `游戏让路中 · ${ev.detail}` : "游戏让路中 · 暂停自动加载",
        badge: "游戏保护",
        tone: "warning",
        showTrack: false,
      };
    case "cooling":
      return {
        title: ev.detail ? `唤醒冷却中 · ${ev.detail}` : "唤醒冷却中 · 请稍后重试",
        badge: "冷却中",
        tone: "warning",
        showTrack: false,
      };
    case "disconnected":
      return {
        title: ev.detail || "与 NebulaGate 网关连接中断",
        badge: "已断线",
        tone: "danger",
        showTrack: false,
      };
    case "failed":
    case "off":
      return {
        title: ev.detail || ev.stage || "远程唤醒不可用",
        badge: ev.phase === "off" ? "常关" : "失败",
        tone: ev.phase === "off" ? "warning" : "danger",
        showTrack: false,
      };
    default:
      return {
        title: "",
        badge: "",
        tone: "accent",
        showTrack: false,
      };
  }
}

export function formatCompactPillLabel(ev: WakeProgressEvent): string {
  switch (ev.phase) {
    case "waking":
      return `${ev.stage || "唤醒"} ${ev.percent}% · ${ev.elapsedSec}s`;
    case "ready_flash":
      return `已就绪 100%`;
    case "paused_manual":
      return "唤醒暂停";
    case "paused_game":
      return "游戏让路";
    case "cooling":
      return "唤醒冷却";
    case "disconnected":
      return "网关断线";
    case "failed":
      return "唤醒失败";
    case "off":
      return "唤醒常关";
    default:
      return "";
  }
}

export function isTerminalAlertPhase(phase: WakePhase): boolean {
  return (
    phase === "paused_manual" ||
    phase === "paused_game" ||
    phase === "cooling" ||
    phase === "failed" ||
    phase === "disconnected"
  );
}
