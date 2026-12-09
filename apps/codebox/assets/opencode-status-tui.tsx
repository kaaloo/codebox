import { Plugin } from "@opencode/plugin/tui";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { For, Show, createMemo, createSignal, onCleanup } from "solid-js";
import {
  buildStatusLines,
  estimateTokens,
  type SegmentTone,
  type StatusBarConfig,
} from "./status-core.ts";

function loadConfig(): StatusBarConfig {
  try {
    const dir = dirname(fileURLToPath(import.meta.url));
    const raw = readFileSync(join(dir, "config.json"), "utf8");
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === "object") {
      return parsed as StatusBarConfig;
    }
  } catch {
    // Missing or unreadable config.json falls back to runtime metadata.
  }
  return {};
}

interface SessionTokenTotals {
  readonly lastContextTokens: number;
  readonly sessionInputTokens: number;
  readonly sessionOutputTokens: number;
}

function summarizeSessionMessages(messages: readonly any[]): SessionTokenTotals {
  let lastContextTokens = 0;
  let sessionInputTokens = 0;
  let sessionOutputTokens = 0;
  let runningEstimate = 0;

  for (const msg of messages) {
    if (!msg || typeof msg !== "object") continue;
    if (msg.type === "assistant") {
      const tokens = msg.tokens;
      const reportedInput =
        (typeof tokens?.input === "number" ? tokens.input : 0) +
        (typeof tokens?.cache?.read === "number" ? tokens.cache.read : 0) +
        (typeof tokens?.cache?.write === "number" ? tokens.cache.write : 0);
      const reportedOutput =
        (typeof tokens?.output === "number" ? tokens.output : 0) +
        (typeof tokens?.reasoning === "number" ? tokens.reasoning : 0);

      const inputForStep = reportedInput > 0 ? reportedInput : runningEstimate;
      const outputForStep = reportedOutput > 0 ? reportedOutput : estimateTokens(msg.content);

      if (inputForStep > 0) {
        lastContextTokens = inputForStep;
        sessionInputTokens += inputForStep;
      }
      sessionOutputTokens += outputForStep;
      runningEstimate += outputForStep;
    } else {
      runningEstimate += estimateTokens(msg);
    }
  }

  return { lastContextTokens, sessionInputTokens, sessionOutputTokens };
}

export default Plugin.define({
  id: "codebox.status",
  setup(context) {
    const config = loadConfig();
    const [lastDispatchContextBySession, setLastDispatchContextBySession] = createSignal<Record<string, number>>({});

    const unsubStepStarted = context.data.on("session.step.started", (event: any) => {
      const sessionID: string | undefined = event?.data?.sessionID;
      const messages = sessionID ? context.data.session.message.list(sessionID) : [];
      const est = Math.max(1, estimateTokens(messages));
      if (sessionID) {
        setLastDispatchContextBySession((prev) => ({ ...prev, [sessionID]: est }));
      }
    });

    const unsubStepEnded = context.data.on("session.step.ended", (event: any) => {
      const sessionID: string | undefined = event?.data?.sessionID;
      const tokens = event?.data?.tokens;
      const reportedInput =
        (typeof tokens?.input === "number" ? tokens.input : 0) +
        (typeof tokens?.cache?.read === "number" ? tokens.cache.read : 0) +
        (typeof tokens?.cache?.write === "number" ? tokens.cache.write : 0);
      if (sessionID && reportedInput > 0) {
        setLastDispatchContextBySession((prev) => ({ ...prev, [sessionID]: reportedInput }));
      }
    });

    const unslot = context.ui.slot({
      replace: "prompt.footer",
      render: (slotInput) => {
        const currentSelection = createMemo(() => context.ui.model.current());
        const providers = createMemo(() => context.data.location.provider.list(context.location) ?? []);
        const models = createMemo(() => context.data.location.model.list(context.location) ?? []);
        const vcs = createMemo(() => context.data.location.vcs.info(context.location));

        const activeProvider = createMemo(() => {
          const sel = currentSelection();
          if (!sel) return undefined;
          return providers().find((p) => p.id === sel.providerID);
        });

        const activeModel = createMemo(() => {
          const sel = currentSelection();
          if (!sel) return undefined;
          return models().find((m) => m.providerID === sel.providerID && m.id === sel.modelID);
        });

        const sessionTotals = createMemo<SessionTokenTotals>(() => {
          const sid = slotInput.sessionID;
          if (!sid) {
            return { lastContextTokens: 0, sessionInputTokens: 0, sessionOutputTokens: 0 };
          }
          const messages = context.data.session.message.list(sid) ?? [];
          return summarizeSessionMessages(messages);
        });

        const isRunning = createMemo(() => {
          const sid = slotInput.sessionID;
          return sid ? context.data.session.status(sid) === "running" : false;
        });

        const lines = createMemo(() => {
          const sel = currentSelection();
          const prov = activeProvider();
          const mod = activeModel();
          const settings = (mod?.settings ?? prov?.settings) as { readonly baseURL?: string } | undefined;
          const totals = sessionTotals();
          const sid = slotInput.sessionID;
          const dispatchCtx = sid ? (lastDispatchContextBySession()[sid] ?? 0) : 0;
          const lastCtx = Math.max(totals.lastContextTokens, isRunning() ? dispatchCtx : 0);

          return buildStatusLines({
            providerID: sel?.providerID,
            providerName: prov?.name,
            baseURL: settings?.baseURL,
            modelDisplayID: sel?.modelID,
            apiModelID: mod?.modelID ?? sel?.modelID,
            thinkingLevel: sel?.variant,
            cwd: context.location?.directory ?? process.cwd(),
            gitBranch: vcs()?.branch?.current,
            running: isRunning(),
            contextWindow: mod?.limit?.context ?? 0,
            lastContextTokens: lastCtx,
            sessionInputTokens: totals.sessionInputTokens,
            sessionOutputTokens: totals.sessionOutputTokens,
            config,
          });
        });

        const toneColor = (tone: SegmentTone) => {
          const theme = context.theme;
          switch (tone) {
            case "accent":
              return theme.hue.accent[500];
            case "muted":
              return theme.text.muted;
            case "mutedBar":
              return theme.text.faint;
            case "success":
              return theme.text.feedback.success.base;
            case "warning":
              return theme.text.feedback.warning.base;
            case "error":
              return theme.text.feedback.error.base;
            default:
              return theme.text.base;
          }
        };

        onCleanup(() => {
          // Slot unmounted; event subscriptions stay owned by plugin cleanup.
        });

        return (
          <box flexDirection="column" width="100%" flexGrow={1} flexShrink={1} minWidth={0}>
            <For each={lines()}>
              {(line) => (
                <text wrapMode="none" truncate>
                  <For each={line}>
                    {(seg) => <span style={{ fg: toneColor(seg.tone) }}>{seg.text}</span>}
                  </For>
                </text>
              )}
            </For>
          </box>
        );
      },
    });

    // Replace OpenCode's built-in sidebar.footer to suppress its "Getting started"
    // card advertising free models and 75+ unmanaged providers via /connect (#523),
    // while keeping the compact workspace/branch location line.
    const unslotSidebarFooter = context.ui.slot({
      replace: "sidebar.footer",
      render: () => {
        const locationLabel = createMemo(() => {
          const dir = context.location?.directory;
          if (!dir) return "";
          const formatted = context.ui.format?.path ? context.ui.format.path(dir) : dir;
          const branch = context.data.location.vcs.info(context.location)?.branch?.current;
          return branch ? `${formatted}:${branch}` : formatted;
        });

        return (
          <Show when={locationLabel()}>
            {(label) => (
              <box id="sidebar.footer.location">
                <text wrapMode="none" truncate style={{ fg: context.theme.text.muted }}>
                  {label()}
                </text>
              </box>
            )}
          </Show>
        );
      },
    });

    return () => {
      unsubStepStarted();
      unsubStepEnded();
      unslot();
      unslotSidebarFooter();
    };
  },
});
