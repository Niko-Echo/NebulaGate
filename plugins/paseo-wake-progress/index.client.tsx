import {
  useAgent,
  useAgents,
  useSettings,
  useSubscription,
  type PluginChatFooterItemProps,
  type PluginClientContext,
  type PluginComposerPillItemProps,
  type PluginComposerPillPopoverProps,
  type PluginSurfaceProps,
  type PluginWorkspaceRowBadgeItemProps,
} from "@getpaseo/plugin/client";
import {
  ComposerPill,
  SettingsCard,
  SettingsSection,
  SettingsSelect,
  SettingsSwitch,
  WorkspaceRowBadge,
  useToast,
} from "@getpaseo/plugin/client/ui";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { StyleSheet, Text, View } from "react-native";
import { formatCompactPillLabel, formatWakeBarSummary, isTerminalAlertPhase } from "./client/format.js";
import { wakePluginSettings, watchWakeProgress, type WakeProgressEvent } from "./shared/contracts.js";

function useLiveAgentWakeState(agentId: string): WakeProgressEvent | null {
  const agentStatus = useAgent(agentId, (a) => a.status);
  const isTurnLive = agentStatus === "running" || agentStatus === "initializing";
  const [visibleEvent, setVisibleEvent] = useState<WakeProgressEvent | null>(null);
  const hideTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const subInput = useMemo(() => ({ agentId }), [agentId]);

  const handleEvent = useCallback((latest: WakeProgressEvent) => {
    if (hideTimerRef.current) {
      clearTimeout(hideTimerRef.current);
      hideTimerRef.current = null;
    }

    if (latest.phase === "hidden") {
      setVisibleEvent(null);
      return;
    }

    setVisibleEvent(latest);

    if (latest.phase === "ready_flash") {
      hideTimerRef.current = setTimeout(() => {
        setVisibleEvent((cur) => (cur?.seq === latest.seq ? null : cur));
      }, 2200);
    } else if (isTerminalAlertPhase(latest.phase)) {
      hideTimerRef.current = setTimeout(() => {
        setVisibleEvent((cur) => (cur?.seq === latest.seq ? null : cur));
      }, 6500);
    }
  }, []);

  useSubscription(watchWakeProgress, subInput, handleEvent);

  useEffect(() => {
    if (!isTurnLive) {
      setVisibleEvent((cur) => {
        if (!cur) return null;
        if (cur.phase === "ready_flash" || isTerminalAlertPhase(cur.phase)) {
          return cur;
        }
        return null;
      });
    }
  }, [isTurnLive]);

  useEffect(() => {
    return () => {
      if (hideTimerRef.current) {
        clearTimeout(hideTimerRef.current);
      }
    };
  }, []);

  return visibleEvent?.agentId === agentId ? visibleEvent : null;
}

// Full-width timeline footer independent of the horizontal composer rail.
function ColdWakeFooterBar({ agentId, theme, layout }: PluginChatFooterItemProps) {
  const ev = useLiveAgentWakeState(agentId);
  const toast = useToast();
  const lastAnnouncedKeyRef = useRef<string>("");
  const announcedWakeStartRef = useRef<boolean>(false);

  useEffect(() => {
    if (!ev || ev.phase === "hidden") {
      lastAnnouncedKeyRef.current = "";
      announcedWakeStartRef.current = false;
      return;
    }
    // Non-repeating milestone toast backup:
    // 1. On compact mobile screens (iPhone), emits a single brief top-overlay notice when cold wake first begins
    //    (covers the 1% edge case where the user manually scrolled far up into old chat history).
    // 2. On terminal alert states (paused_manual, paused_game, cooling, failed, disconnected), emits a single alert.
    // Never repeats on 1-2s elapsed-second ticks and never steals keyboard focus.
    if (ev.phase === "waking" && layout.compact && !announcedWakeStartRef.current) {
      announcedWakeStartRef.current = true;
      const summary = formatWakeBarSummary(ev);
      toast.show(`${summary.title}（${summary.badge}）`, {
        variant: "info",
        durationMs: 2800,
      });
      return;
    }

    const milestoneKey = `${ev.phase}:${ev.detail ?? ""}`;
    if (milestoneKey === lastAnnouncedKeyRef.current) return;
    lastAnnouncedKeyRef.current = milestoneKey;

    if (isTerminalAlertPhase(ev.phase)) {
      const summary = formatWakeBarSummary(ev);
      toast.show(summary.title, {
        variant: summary.tone === "danger" ? "error" : "warning",
        durationMs: 3600,
      });
    }
  }, [ev, layout.compact, toast]);

  const styles = useMemo(() => createBarStyles(theme, layout.compact), [theme, layout.compact]);

  if (!ev || ev.phase === "hidden") {
    return null;
  }

  const summary = formatWakeBarSummary(ev);
  const fillColor =
    summary.tone === "success"
      ? theme.colors.statusSuccess
      : summary.tone === "warning"
        ? theme.colors.statusWarning
        : summary.tone === "danger"
          ? theme.colors.statusDanger
          : theme.colors.accent;

  const clampedPct = Math.max(0, Math.min(100, ev.percent));

  return (
    <View
      style={styles.card}
      accessibilityRole="progressbar"
      accessibilityLabel={`${summary.title} ${summary.badge}`}
      testID="nebulagate-cold-wake-bar"
    >
      <View style={styles.headerRow}>
        <View style={[styles.dot, { backgroundColor: fillColor }]} />
        <Text style={styles.title} numberOfLines={1} ellipsizeMode="tail">
          {summary.title}
        </Text>
        <Text style={[styles.badge, { color: fillColor }]} numberOfLines={1}>
          {summary.badge}
        </Text>
      </View>
      {summary.showTrack ? (
        <View style={styles.track}>
          <View style={[styles.fill, { width: `${clampedPct}%`, backgroundColor: fillColor }]} />
        </View>
      ) : null}
    </View>
  );
}

function WakeDetailPopover({ agentId, theme, close }: PluginComposerPillPopoverProps) {
  const ev = useLiveAgentWakeState(agentId);
  const summary = ev ? formatWakeBarSummary(ev) : null;
  return (
    <View style={{ padding: 14, gap: 8 }}>
      <Text style={{ color: theme.colors.foreground, fontWeight: "600", fontSize: 15 }}>
        NebulaGate 模型唤醒状态
      </Text>
      <Text style={{ color: theme.colors.foregroundMuted, fontSize: 13 }}>
        {summary && summary.title
          ? `${summary.title}（${summary.badge}）`
          : "当前无冷启动加载任务（模型已就绪或处于空闲态）。"}
      </Text>
      <Text
        onPress={close}
        style={{ color: theme.colors.accent, fontSize: 13, marginTop: 4, fontWeight: "500" }}
      >
        关闭
      </Text>
    </View>
  );
}

/**
 * Secondary supplementary pill in ComposerTrackBar (never relied upon as the sole indicator on narrow
 * screens where horizontal track scrolling could push pills off-screen; tapping opens a detail sheet).
 */
function ColdWakeComposerPill({ agentId, openPopover }: PluginComposerPillItemProps) {
  const ev = useLiveAgentWakeState(agentId);
  const handlePress = useCallback(() => {
    openPopover(WakeDetailPopover);
  }, [openPopover]);

  if (!ev || ev.phase === "hidden") {
    return null;
  }
  const label = formatCompactPillLabel(ev);
  if (!label) return null;

  return <ComposerPill icon="Cpu" label={label} title={`NebulaGate: ${label}`} onPress={handlePress} />;
}

function ActiveAgentWorkspaceBadge({ agentId }: { agentId: string }) {
  const ev = useLiveAgentWakeState(agentId);
  if (!ev || ev.phase !== "waking") return null;
  return (
    <WorkspaceRowBadge
      icon="Cpu"
      tone="info"
      label={`唤醒 ${ev.percent}%`}
      accessibilityLabel={`NebulaGate 模型唤醒 ${ev.percent}%`}
    />
  );
}

/**
 * Workspace sidebar row badge when any agent in the workspace is cold-waking.
 */
function ColdWakeWorkspaceBadge({ workspaceId }: PluginWorkspaceRowBadgeItemProps) {
  const activeAgents = useAgents({
    where: (a) =>
      a.workspaceId === workspaceId &&
      !a.background &&
      (a.status === "running" || a.status === "initializing"),
  });
  const firstActive = activeAgents[0];
  if (!firstActive) return null;
  return <ActiveAgentWorkspaceBadge agentId={firstActive.id} />;
}

function WakeSettingsScreen(_props: PluginSurfaceProps) {
  const state = useSettings(wakePluginSettings);
  if (state.status !== "ready") {
    return null;
  }
  return (
    <SettingsSection title="NebulaGate 冷启动加载进度">
      <SettingsCard>
        <SettingsSwitch
          label="显示冷启动进度条"
          hint="仅在 NebulaGate 模型冷启动唤醒时显示阶段、百分比与耗时；模型已就绪的热请求完全静默。"
          value={state.values.enabled}
          onValueChange={(enabled) => void state.save({ ...state.values, enabled }, state.revision)}
        />
        <SettingsSelect
          label="轮询更新间隔"
          hint="冷启动期间向主机只读状态接口拉取阶段的周期。"
          value={String(state.values.pollIntervalMs)}
          options={[
            { label: "1.0 秒", value: "1000" },
            { label: "1.5 秒（推荐）", value: "1500" },
            { label: "2.0 秒", value: "2000" },
          ]}
          onValueChange={(v) => void state.save({ ...state.values, pollIntervalMs: Number(v) }, state.revision)}
        />
      </SettingsCard>
    </SettingsSection>
  );
}

function createBarStyles(theme: PluginChatFooterItemProps["theme"], compact: boolean) {
  return StyleSheet.create({
    card: {
      width: "100%",
      alignSelf: "flex-start",
      marginTop: compact ? 6 : 8,
      marginBottom: compact ? 4 : 6,
      paddingHorizontal: compact ? 10 : 12,
      paddingVertical: compact ? 7 : 9,
      borderRadius: 10,
      borderWidth: 1,
      borderColor: theme.colors.border,
      backgroundColor: theme.colors.surface1,
      gap: 6,
    },
    headerRow: {
      flexDirection: "row",
      alignItems: "center",
      justifyContent: "flex-start",
      gap: 7,
      minWidth: 0,
    },
    dot: {
      width: 7,
      height: 7,
      borderRadius: 999,
      flexShrink: 0,
    },
    title: {
      flex: 1,
      minWidth: 0,
      color: theme.colors.foreground,
      fontSize: compact ? 12 : 13,
      fontWeight: "500",
    },
    badge: {
      flexShrink: 0,
      fontSize: compact ? 11 : 12,
      fontWeight: "600",
      fontVariant: ["tabular-nums"],
    },
    track: {
      width: "100%",
      height: compact ? 4 : 5,
      borderRadius: 999,
      backgroundColor: theme.colors.surface2,
      overflow: "hidden",
    },
    fill: {
      height: "100%",
      borderRadius: 999,
    },
  });
}

export default function contribute(client: PluginClientContext) {
  const cleanups: Array<() => void | Promise<void>> = [];

  cleanups.push(
    client.addSettingsScreen({
      id: "wake-progress-settings",
      title: "NebulaGate 加载进度",
      icon: "Cpu",
      Component: WakeSettingsScreen,
    }),
  );

  if (client.addChatFooterItem) {
    cleanups.push(
      client.addChatFooterItem({
        id: "cold-wake-bar",
        Component: ColdWakeFooterBar,
      }),
    );
  }

  if (client.addComposerPillItem) {
    cleanups.push(
      client.addComposerPillItem({
        id: "cold-wake-pill",
        title: "NebulaGate 唤醒进度",
        Component: ColdWakeComposerPill,
      }),
    );
  }

  if (client.addWorkspaceRowBadgeItem) {
    cleanups.push(
      client.addWorkspaceRowBadgeItem({
        id: "cold-wake-workspace-badge",
        title: "NebulaGate 唤醒状态",
        icon: "Cpu",
        Component: ColdWakeWorkspaceBadge,
      }),
    );
  }

  return () => {
    for (const fn of cleanups) {
      void fn();
    }
  };
}
