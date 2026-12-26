import {
  useAgents,
  useSettings,
  type PluginChatFooterItemProps,
  type PluginClientContext,
  type PluginComposerPillItemProps,
  type PluginComposerPillPopoverProps,
  type PluginSurfaceProps,
  type PluginTimelineItemProps,
  type PluginWorkspaceRowBadgeItemProps,
} from "@getpaseo/plugin/client";
import {
  ComposerPill,
  SettingsCard,
  SettingsSection,
  SettingsSelect,
  SettingsSwitch,
  WorkspaceRowBadge,
} from "@getpaseo/plugin/client/ui";
import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { StyleSheet, Text, View } from "react-native";
import { z } from "zod";
import { formatCompactPillLabel, formatWakeBarSummary } from "./client/format.js";
import { wakePluginSettings, watchWakeProgress, type WakeProgressEvent } from "./shared/contracts.js";

import { createWakeStore } from "./client/wake.js";

function channel(client: PluginClientContext, agentId: string) {
  const store = createWakeStore(agentId);
  let users = 0, generation = 0;
  let idle: ReturnType<typeof setTimeout> | undefined;
  let release: (() => void) | undefined;
  function stop() {
    clearTimeout(idle);
    generation++;
    release?.();
    release = undefined;
    store.reset();
  }
  function subscribe(fn: () => void) {
    clearTimeout(idle);
    const off = store.listen(fn);
    users++;
    if (!release) {
      const token = ++generation;
      const closed = () => {
        if (token === generation) stop();
      };
      try {
        const handle = client.subscribe(watchWakeProgress, { agentId }, ev => {
          if (token === generation) store.receive(ev);
        }, { onClosed: closed });
        if (token === generation) release = handle;
        void handle.ready?.catch(closed);
      } catch {
        closed();
      }
    }
    return () => {
      off();
      // Keep the original clock through brief tab changes and React remounts.
      if (--users === 0 && release) idle = setTimeout(stop, 1550);
    };
  }
  return { ...store, subscribe, stop };
}

type Channel = ReturnType<typeof channel>;

function useFrame(store: Channel, ev: WakeProgressEvent) {
  const [, redraw] = useState(0);
  useEffect(() => {
    const timer = setInterval(() => {
      redraw(n => n + 1);
      if (!store.frame().moving) clearInterval(timer);
    }, 25);
    return () => clearInterval(timer);
  }, [store, ev]);
  return store.frame();
}

function ColdWakeBar({
  store,
  ev,
  theme,
  layout,
}: {
  store: Channel;
  ev: WakeProgressEvent;
  theme: PluginChatFooterItemProps["theme"];
  layout: PluginChatFooterItemProps["layout"];
}) {
  const { percent: animated, scale } = useFrame(store, ev);
  const styles = useMemo(() => createBarStyles(theme, layout.compact), [theme, layout.compact]);
  const summary = formatWakeBarSummary(ev);
  const fillColor =
    summary.tone === "success"
      ? theme.colors.statusSuccess
      : summary.tone === "warning"
        ? theme.colors.statusWarning
        : summary.tone === "danger"
          ? theme.colors.statusDanger
          : theme.colors.accent;

  const clampedPct = Math.min(ev.phase === "ready_flash" ? 100 : 99, animated);

  return (
    <View
      style={[styles.card, scale < 1 && {
        opacity: scale, overflow: "hidden", maxHeight: (layout.compact ? 48 : 56) * scale,
        paddingVertical: (layout.compact ? 7 : 9) * scale,
        marginTop: (layout.compact ? 6 : 8) * scale,
        marginBottom: (layout.compact ? 4 : 6) * scale, borderWidth: scale,
      }]}
      accessibilityRole="progressbar"
      accessibilityLabel={`${summary.title} ${summary.badge}`}
      testID="nebulagate-cold-wake-bar"
    >
      <View style={styles.headerRow}>
        <View style={[styles.dot, { backgroundColor: fillColor }]} />
        <Text style={styles.title} numberOfLines={1} ellipsizeMode="tail">
          {layout.compact && ev.phase === "waking" ? ev.stage : summary.title}
        </Text>
        <Text style={[styles.badge, { color: fillColor }]} numberOfLines={1}>
          {summary.showTrack ? `${Math.floor(clampedPct)}% · ${ev.elapsedSec}s` : summary.badge}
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

const anchorSchema = z.object({ round: z.string().min(1) });

function createSurfaces(client: PluginClientContext) {
  const channels = new Map<string, Channel>();
  function get(id: string) {
    let store = channels.get(id);
    if (!store) {
      store = channel(client, id);
      channels.set(id, store);
    }
    return store;
  }
  function useLiveAgentWakeState(id: string) {
    const store = get(id);
    return useSyncExternalStore(store.subscribe, store.read, store.read);
  }
  // Historical rows are local readers only. Visible host surfaces own the wire.
  function Anchor({ agentId, item, theme, layout }: PluginTimelineItemProps<z.infer<typeof anchorSchema>>) {
    const store = get(agentId);
    const read = () => store.read(item.data.round);
    const ev = useSyncExternalStore(store.listen, read, read);
    return ev ? <ColdWakeBar store={store} ev={ev} theme={theme} layout={layout} /> : null;
  }
  function Footer({ agentId }: PluginChatFooterItemProps) {
    useLiveAgentWakeState(agentId);
    return null;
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

  return { Anchor, Footer, ColdWakeComposerPill, ColdWakeWorkspaceBadge,
    dispose() {
      for (const store of channels.values()) store.stop();
      channels.clear();
    },
  };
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

  const { Anchor, Footer, ColdWakeComposerPill, ColdWakeWorkspaceBadge, dispose } = createSurfaces(client);
  cleanups.push(dispose, client.addTimelineRenderer({
    kind: "nebulagate-wake-anchor",
    version: 1,
    schema: anchorSchema,
    Component: Anchor,
  }));

  if (client.addChatFooterItem) {
    cleanups.push(
      client.addChatFooterItem({
        id: "cold-wake-bar",
        Component: Footer,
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
