/**
 * Barre d'état générique pour Pi (remplace le footer), alignée avec le plugin
 * TUI OpenCode de codebox (#318).
 */
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { truncateToWidth } from "@earendil-works/pi-tui";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  buildStatusLines,
  estimateTokens,
  summarizePiBranch,
  type SegmentTone,
  type SessionTokenSummary,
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

function readBranchSummary(ctx: any): SessionTokenSummary {
  try {
    const branch = ctx?.sessionManager?.getBranch?.();
    if (Array.isArray(branch)) {
      return summarizePiBranch(branch);
    }
  } catch {
    // Ignore session manager errors and render zeroed counters.
  }
  return { lastContextTokens: 0, sessionInputTokens: 0, sessionOutputTokens: 0 };
}

function currentSessionKey(ctx: any): string | undefined {
  try {
    const id = ctx?.sessionManager?.getSessionId?.() ?? ctx?.sessionManager?.getSessionFile?.();
    return typeof id === "string" && id ? id : undefined;
  } catch {
    return undefined;
  }
}

export default function (pi: ExtensionAPI) {
  const config = loadConfig();

  let inFlightTokens = 0;
  let activeSessionKey: string | undefined;
  let render = () => {};

  pi.on("before_provider_request", async (e: any, ctx: any) => {
    const n = estimateTokens(e?.payload);
    activeSessionKey = currentSessionKey(ctx);
    inFlightTokens = n;
    render();
  });

  pi.on("session_start", async (_e: any, ctx: any) => {
    inFlightTokens = 0;
    activeSessionKey = currentSessionKey(ctx);
    ctx.ui.setFooter((tui: any, theme: any, footerData: any) => {
      render = () => tui.requestRender();
      const unsubBranch = footerData.onBranchChange(render);

      const paint = (text: string, tone: SegmentTone): string => {
        switch (tone) {
          case "accent":
            return theme.fg("accent", text);
          case "muted":
            return theme.fg("dim", text);
          case "mutedBar":
            return theme.fg("borderMuted", text);
          case "success":
            return theme.fg("success", text);
          case "warning":
            return theme.fg("warning", text);
          case "error":
            return theme.fg("error", text);
          default:
            return text;
        }
      };

      return {
        dispose: unsubBranch,
        invalidate() {},
        render(width: number): string[] {
          const sessionKey = currentSessionKey(ctx);
          if (sessionKey !== activeSessionKey) {
            activeSessionKey = sessionKey;
            inFlightTokens = 0;
          }
          const branch = readBranchSummary(ctx);
          const lastContext = inFlightTokens > 0 ? Math.max(branch.lastContextTokens, inFlightTokens) : branch.lastContextTokens;
          const sessionInput = branch.sessionInputTokens + inFlightTokens;
          const model = ctx.model;
          const thinking = model?.reasoning ? pi.getThinkingLevel() : undefined;

          const lines = buildStatusLines({
            providerID: model?.provider,
            baseURL: model?.baseUrl,
            modelDisplayID: model?.id,
            apiModelID: model?.id,
            thinkingLevel: thinking,
            cwd: ctx.cwd,
            gitBranch: footerData.getGitBranch(),
            contextWindow: model?.contextWindow ?? 0,
            lastContextTokens: lastContext,
            sessionInputTokens: sessionInput,
            sessionOutputTokens: branch.sessionOutputTokens,
            config,
          });

          return lines.map((line) =>
            truncateToWidth(line.map((seg) => paint(seg.text, seg.tone)).join(""), width),
          );
        },
      };
    });
  });

  pi.on("model_select", async () => {
    render();
  });

  pi.on("turn_end", async () => {
    inFlightTokens = 0;
    render();
  });
}
