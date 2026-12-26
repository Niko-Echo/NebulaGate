import { defineSettings, defineSubscription } from "@getpaseo/plugin";
import { z } from "zod";

export const WakePhaseSchema = z.enum([
  "hidden",
  "waking",
  "ready_flash",
  "paused_manual",
  "paused_game",
  "cooling",
  "failed",
  "disconnected",
  "off",
]);

export type WakePhase = z.infer<typeof WakePhaseSchema>;

export const WakeProgressEventSchema = z.object({
  agentId: z.string().min(1),
  round: z.string().optional(),
  ageMs: z.number().nonnegative().optional(),
  phase: WakePhaseSchema,
  percent: z.number().int().min(0).max(100),
  stage: z.string().max(64),
  elapsedSec: z.number().int().min(0),
  detail: z.string().max(120).optional(),
  seq: z.number().int().nonnegative(),
});

export type WakeProgressEvent = z.infer<typeof WakeProgressEventSchema>;

export const watchWakeProgress = defineSubscription({
  name: "nebulagate.wake.watch",
  input: z.object({
    agentId: z.string().min(1).max(128),
  }),
  event: WakeProgressEventSchema,
});

export const wakePluginSettings = defineSettings({
  id: "wake_progress",
  scope: "host",
  version: 1,
  schema: z.object({
    enabled: z.boolean().default(true),
    pollIntervalMs: z.number().int().min(1000).max(5000).default(1500),
    readyFlashMs: z.number().int().min(800).max(5000).default(2200),
  }),
});
